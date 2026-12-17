// Exports one Warcraft Logs fight as a healing timeline: the raid's players with their maximum health,
// every hit they took, and where they stood over time, for the sim's log replay fight.
//
//	go run ./tools/wcl_timeline -fight 85 -healer Gholiat -o timeline.json https://forever.warcraftlogs.com/reports/<code>
//
// The output is the HealingTimeline proto as JSON, for the Healing: Log Replay target's healing_timeline.
// Credentials: WCL_CLIENT_ID and WCL_CLIENT_SECRET from the environment, else KEY=VALUE lines in
// ~/.config/warcraftlogs/credentials. Client credentials reach public reports only.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const tokenURL = "https://www.warcraftlogs.com/oauth/token"

// The Forever site's own API host first, in case it serves its reports alone, then the main one.
var apiURLs = []string{"https://forever.warcraftlogs.com/api/v2/client", "https://www.warcraftlogs.com/api/v2/client"}

type Player struct {
	ID        int     `json:"id"`
	Name      string  `json:"name"`
	Class     string  `json:"class"`
	MaxHealth float64 `json:"maxHealth"`
}

type Hit struct {
	T        float64 `json:"t"` // Seconds from the pull.
	Player   int     `json:"player"`
	Amount   float64 `json:"amount"`   // Health lost.
	Absorbed float64 `json:"absorbed"` // Taken by a shield instead: healing of a kind, kept apart.
	Ability  int     `json:"ability"`
	// Before armor, resists and absorbs, and the ability's school mask (1 physical), so the sim can put its
	// own healer's armor on a physical hit.
	Unmitigated float64 `json:"unmitigated,omitempty"`
	School      int     `json:"school,omitempty"`
}

// A heal someone in the raid cast, replayed in full so it overheals in the sim wherever it finds less to heal.
type Heal struct {
	T        float64 `json:"t"`
	Source   int     `json:"source"`
	Target   int     `json:"target"`
	Amount   float64 `json:"amount"`   // Health it restored in the log.
	Overheal float64 `json:"overheal"` // What it would have restored past full health.
	Ability  int     `json:"ability"`
	Tick     bool    `json:"tick,omitempty"`
	// A Prayer of Mending proc: the replay simulates those, since they answer heals.
	PrayerOfMending bool `json:"prayerOfMending,omitempty"`
}

type Cast struct {
	T      float64 `json:"t"`
	Source int     `json:"source"`
	Target int     `json:"target"`
}

type Spot struct {
	T      float64 `json:"t"`
	Player int     `json:"player"`
	X      float64 `json:"x"` // Yards.
	Y      float64 `json:"y"`
}

type Timeline struct {
	Report    string   `json:"report"`
	Fight     int      `json:"fight"`
	Name      string   `json:"name"`
	Duration  float64  `json:"duration"` // Seconds.
	Players   []Player `json:"players"`
	Hits      []Hit    `json:"hits"`
	Heals     []Heal   `json:"heals"`
	Positions []Spot   `json:"positions"`
	Mending   []Cast   `json:"prayerOfMendingCasts"`
	Replaced  int      `json:"replacedPlayer,omitempty"` // The healer the sim plays.
	Healers   []Healer `json:"healers,omitempty"`        // The others, which the replay can simulate too.
}

// A healer of the fight as the log has them at the pull.
type Healer struct {
	Player   int    `json:"player"`
	Class    string `json:"class"`
	Spec     string `json:"spec"`
	Items    []int  `json:"items"`    // By inventory slot, head first.
	Enchants []int  `json:"enchants"` // Permanent enchants by the same slots.
}

func main() {
	fight := flag.Int("fight", 0, "fight id; taken from the link's fight= when 0")
	out := flag.String("o", "", "output file; stdout when empty")
	healer := flag.String("healer", "", "the player the sim heals in place of, by name")
	kills := flag.String("kills", "", "export every boss kill the healer was in to this folder, one file per fight")
	since := flag.Int64("since", 0, "with -kills: only kills that started at or after this unix time (seconds)")
	flag.Parse()
	if flag.NArg() != 1 {
		fail("usage: wcl_timeline [-fight N] [-o file | -kills folder] [-healer name] <report link or code>")
	}
	code, linkFight := parseReport(flag.Arg(0))
	if *kills != "" {
		if *healer == "" {
			fail("-kills needs -healer")
		}
		exportKills(code, *healer, *kills, *since)
		return
	}
	if *fight == 0 {
		*fight = linkFight
	}
	if *fight == 0 {
		fail("no fight id: pass -fight or a link with fight=")
	}
	token := accessToken()
	api := pickAPI(token, code)
	tl := export(api, token, code, *fight)
	if *healer != "" && !replace(&tl, *healer) {
		fail("no player named " + *healer)
	}
	data, _ := json.MarshalIndent(tl, "", " ")
	if *out == "" {
		os.Stdout.Write(append(data, '\n'))
	} else if err := os.WriteFile(*out, data, 0o644); err != nil {
		fail(err.Error())
	}
	fmt.Fprintf(os.Stderr, "%s fight %d %q: %.0f s, %d players, %d hits, %d heals, %d positions, %d Prayer of Mending casts (via %s)\n",
		code, *fight, tl.Name, tl.Duration, len(tl.Players), len(tl.Hits), len(tl.Heals), len(tl.Positions), len(tl.Mending), api)
}

// Marks the player the sim heals in place of, by its first name or full name.
func replace(tl *Timeline, healer string) bool {
	for _, p := range tl.Players {
		if strings.EqualFold(strings.Fields(p.Name)[0], healer) || strings.EqualFold(p.Name, healer) {
			tl.Replaced = p.ID
		}
	}
	var others []Healer
	for _, h := range tl.Healers {
		if h.Player != tl.Replaced {
			others = append(others, h)
		}
	}
	tl.Healers = others
	return tl.Replaced != 0
}

// Every boss kill in the report the healer took part in, each to <folder>/<code>-<fight>-<healer>.json.
func exportKills(code, healer, folder string, since int64) {
	token := accessToken()
	api := pickAPI(token, code)
	var res struct {
		ReportData struct {
			Report struct {
				StartTime float64 `json:"startTime"` // Unix time in ms; the fights' times count from it.
				Fights    []struct {
					ID              int     `json:"id"`
					Name            string  `json:"name"`
					EncounterID     int     `json:"encounterID"`
					Kill            bool    `json:"kill"`
					StartTime       float64 `json:"startTime"`
					EndTime         float64 `json:"endTime"`
					FriendlyPlayers []int   `json:"friendlyPlayers"`
				} `json:"fights"`
				MasterData struct {
					Actors []struct {
						ID   int    `json:"id"`
						Name string `json:"name"`
					} `json:"actors"`
				} `json:"masterData"`
			} `json:"report"`
		} `json:"reportData"`
	}
	if err := query(api, token, `query($c:String){reportData{report(code:$c){startTime
		fights(killType:Kills){id name encounterID kill startTime endTime friendlyPlayers}
		masterData{actors(type:"Player"){id name}}}}}`, map[string]any{"c": code}, &res); err != nil {
		fail(err.Error())
	}
	rep := res.ReportData.Report
	id := 0
	for _, a := range rep.MasterData.Actors {
		if strings.EqualFold(strings.Fields(a.Name)[0], healer) || strings.EqualFold(a.Name, healer) {
			id = a.ID
		}
	}
	if id == 0 {
		fail("no player named " + healer + " in " + code)
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		fail(err.Error())
	}
	n := 0
	for _, f := range rep.Fights {
		if f.EncounterID == 0 || !f.Kill || !slices.Contains(f.FriendlyPlayers, id) {
			continue
		}
		if start := int64((rep.StartTime + f.StartTime) / 1000); start < since {
			fmt.Fprintf(os.Stderr, "%s fight %d %q: before the cutoff, skipped\n", code, f.ID, f.Name)
			continue
		}
		tl := export(api, token, code, f.ID)
		if !replace(&tl, healer) {
			continue
		}
		data, _ := json.MarshalIndent(tl, "", " ")
		// The healer in the name too: one report can give a fight for each of its healers.
		path := filepath.Join(folder, fmt.Sprintf("%s-%d-%s.json", code, f.ID, strings.ToLower(strings.Fields(healer)[0])))
		if err := os.WriteFile(path, data, 0o644); err != nil {
			fail(err.Error())
		}
		n++
		fmt.Fprintf(os.Stderr, "%s fight %d %q: %.0f s, %d players, %d hits on everyone -> %s\n", code, f.ID, tl.Name, tl.Duration, len(tl.Players), len(tl.Hits), path)
	}
	fmt.Fprintf(os.Stderr, "%d kills exported\n", n)
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}

func parseReport(arg string) (string, int) {
	if m := regexp.MustCompile(`reports/([A-Za-z0-9]+)`).FindStringSubmatch(arg); m != nil {
		fight := 0
		if u, err := url.Parse(arg); err == nil {
			fight, _ = strconv.Atoi(u.Query().Get("fight"))
		}
		return m[1], fight
	}
	return arg, 0
}

func credentials() (string, string) {
	id, secret := os.Getenv("WCL_CLIENT_ID"), os.Getenv("WCL_CLIENT_SECRET")
	if id != "" && secret != "" {
		return id, secret
	}
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, ".config", "warcraftlogs", "credentials")
	f, err := os.Open(path)
	if err != nil {
		fail("no credentials: set WCL_CLIENT_ID and WCL_CLIENT_SECRET, or write them to " + path)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		switch {
		case !ok:
		case strings.TrimSpace(k) == "WCL_CLIENT_ID":
			id = strings.TrimSpace(v)
		case strings.TrimSpace(k) == "WCL_CLIENT_SECRET":
			secret = strings.TrimSpace(v)
		}
	}
	if id == "" || secret == "" {
		fail(path + " needs WCL_CLIENT_ID=... and WCL_CLIENT_SECRET=... lines")
	}
	return id, secret
}

func accessToken() string {
	id, secret := credentials()
	req, _ := http.NewRequest("POST", tokenURL, strings.NewReader("grant_type=client_credentials"))
	req.SetBasicAuth(id, secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var res struct {
		AccessToken string `json:"access_token"`
	}
	if status, body := do(req, &res); status != 200 || res.AccessToken == "" {
		fail(fmt.Sprintf("token request failed: HTTP %d %s", status, body))
	}
	return res.AccessToken
}

var client = &http.Client{Timeout: 60 * time.Second}

func do(req *http.Request, into any) (int, string) {
	resp, err := client.Do(req)
	if err != nil {
		fail(err.Error())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 {
		if err := json.Unmarshal(body, into); err != nil {
			fail("bad JSON: " + err.Error())
		}
	}
	return resp.StatusCode, string(body[:min(len(body), 300)])
}

func query(api, token, q string, vars map[string]any, into any) error {
	payload, _ := json.Marshal(map[string]any{"query": q, "variables": vars})
	req, _ := http.NewRequest("POST", api, bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	var res struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	status, body := do(req, &res)
	if status != 200 {
		return fmt.Errorf("HTTP %d %s", status, body)
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("%s", res.Errors[0].Message)
	}
	return json.Unmarshal(res.Data, into)
}

// The first API host that knows the report.
func pickAPI(token, code string) string {
	var errs []string
	for _, api := range apiURLs {
		var res struct {
			ReportData struct {
				Report *struct{ Code string } `json:"report"`
			} `json:"reportData"`
		}
		err := query(api, token, `query($c:String){reportData{report(code:$c){code}}}`, map[string]any{"c": code}, &res)
		if err == nil && res.ReportData.Report != nil {
			return api
		}
		errs = append(errs, fmt.Sprintf("%s: %v", api, err))
	}
	fail("no API host knows report " + code + ":\n  " + strings.Join(errs, "\n  "))
	return ""
}

type event struct {
	Timestamp     float64  `json:"timestamp"`
	Type          string   `json:"type"`
	SourceID      int      `json:"sourceID"`
	TargetID      int      `json:"targetID"`
	AbilityGameID int      `json:"abilityGameID"`
	Amount        float64  `json:"amount"`
	Unmitigated   float64  `json:"unmitigatedAmount"`
	Absorbed      float64  `json:"absorbed"`
	Overheal      float64  `json:"overheal"`
	Tick          bool     `json:"tick"`
	ResourceActor int      `json:"resourceActor"` // Whose health and spot the event carries: 1 the source, 2 the target.
	MaxHitPoints  float64  `json:"maxHitPoints"`
	X             *float64 `json:"x"`
	Y             *float64 `json:"y"`
}

func export(api, token, code string, fightID int) Timeline {
	var meta struct {
		ReportData struct {
			Report struct {
				Fights []struct {
					ID        int     `json:"id"`
					Name      string  `json:"name"`
					StartTime float64 `json:"startTime"`
					EndTime   float64 `json:"endTime"`
				} `json:"fights"`
				MasterData struct {
					Actors []struct {
						ID      int    `json:"id"`
						Name    string `json:"name"`
						SubType string `json:"subType"`
					} `json:"actors"`
					Abilities []struct {
						GameID int    `json:"gameID"`
						Name   string `json:"name"`
						Type   string `json:"type"` // The school mask, as text.
					} `json:"abilities"`
				} `json:"masterData"`
			} `json:"report"`
		} `json:"reportData"`
	}
	err := query(api, token, `query($c:String,$f:[Int]){reportData{report(code:$c){
		fights(fightIDs:$f){id name startTime endTime}
		masterData{actors(type:"Player"){id name subType} abilities{gameID name type}}}}}`, map[string]any{"c": code, "f": []int{fightID}}, &meta)
	if err != nil {
		fail("report: " + err.Error())
	}
	rep := meta.ReportData.Report
	if len(rep.Fights) == 0 {
		fail(fmt.Sprintf("report %s has no fight %d", code, fightID))
	}
	f := rep.Fights[0]
	tl := Timeline{Report: code, Fight: fightID, Name: f.Name, Duration: (f.EndTime - f.StartTime) / 1000}

	mending := map[int]bool{}
	school := map[int]int{}
	for _, a := range rep.MasterData.Abilities {
		school[a.GameID], _ = strconv.Atoi(a.Type)
		if a.Name == "Prayer of Mending" {
			mending[a.GameID] = true
		}
	}
	players := map[int]*Player{}
	for _, a := range rep.MasterData.Actors {
		players[a.ID] = &Player{ID: a.ID, Name: a.Name, Class: a.SubType}
	}
	seen := map[int]bool{}
	at := func(e event) float64 { return (e.Timestamp - f.StartTime) / 1000 }
	note := func(e event) {
		who := e.TargetID
		if e.ResourceActor == 1 {
			who = e.SourceID
		}
		p := players[who]
		if p == nil || e.X == nil || e.Y == nil {
			return
		}
		seen[who] = true
		p.MaxHealth = max(p.MaxHealth, e.MaxHitPoints)
		// Warcraft Logs gives map coordinates in hundredths of a yard. TODO: check against a known distance.
		tl.Positions = append(tl.Positions, Spot{T: at(e), Player: who, X: *e.X / 100, Y: *e.Y / 100})
	}
	for _, dataType := range []string{"DamageTaken", "Healing"} {
		for _, e := range events(api, token, code, fightID, f.StartTime, f.EndTime, dataType, 0) {
			note(e)
			if dataType == "DamageTaken" && e.Type == "damage" && players[e.TargetID] != nil {
				seen[e.TargetID] = true
				tl.Hits = append(tl.Hits, Hit{T: at(e), Player: e.TargetID, Amount: e.Amount, Absorbed: e.Absorbed, Ability: e.AbilityGameID,
					Unmitigated: e.Unmitigated, School: school[e.AbilityGameID]})
			}
			// Heals on players only; shields' absorbs are left out, the hits already carry them.
			if dataType == "Healing" && e.Type == "heal" && players[e.TargetID] != nil {
				seen[e.TargetID] = true
				tl.Heals = append(tl.Heals, Heal{T: at(e), Source: e.SourceID, Target: e.TargetID, Amount: e.Amount, Overheal: e.Overheal, Ability: e.AbilityGameID, Tick: e.Tick, PrayerOfMending: mending[e.AbilityGameID]})
			}
		}
	}
	for id := range mending {
		for _, e := range events(api, token, code, fightID, f.StartTime, f.EndTime, "Casts", id) {
			if e.Type == "cast" && players[e.TargetID] != nil {
				tl.Mending = append(tl.Mending, Cast{T: at(e), Source: e.SourceID, Target: e.TargetID})
			}
		}
	}
	sort.SliceStable(tl.Mending, func(i, j int) bool { return tl.Mending[i].T < tl.Mending[j].T })
	for id, p := range players {
		if seen[id] {
			tl.Players = append(tl.Players, *p)
		}
	}
	sort.Slice(tl.Players, func(i, j int) bool { return tl.Players[i].ID < tl.Players[j].ID })
	tl.Healers = healers(api, token, code, fightID, f.StartTime, f.EndTime)
	sort.SliceStable(tl.Hits, func(i, j int) bool { return tl.Hits[i].T < tl.Hits[j].T })
	sort.SliceStable(tl.Heals, func(i, j int) bool { return tl.Heals[i].T < tl.Heals[j].T })
	sort.SliceStable(tl.Positions, func(i, j int) bool { return tl.Positions[i].T < tl.Positions[j].T })
	return tl
}

// Every event of the type in the fight, page by page; of one ability only when ability is not 0.
func events(api, token, code string, fightID int, start, end float64, dataType string, ability int) []event {
	filter := ""
	if ability != 0 {
		filter = fmt.Sprintf(",abilityID:%d", ability)
	}
	var all []event
	for from := start; ; {
		var res struct {
			ReportData struct {
				Report struct {
					Events struct {
						Data              []event  `json:"data"`
						NextPageTimestamp *float64 `json:"nextPageTimestamp"`
					} `json:"events"`
				} `json:"report"`
			} `json:"reportData"`
		}
		err := query(api, token, `query($c:String,$f:[Int],$s:Float,$e:Float){reportData{report(code:$c){
			events(fightIDs:$f,startTime:$s,endTime:$e,dataType:`+dataType+filter+`,includeResources:true,limit:10000){data nextPageTimestamp}}}}`,
			map[string]any{"c": code, "f": []int{fightID}, "s": from, "e": end}, &res)
		if err != nil {
			fail(dataType + " events: " + err.Error())
		}
		ev := res.ReportData.Report.Events
		all = append(all, ev.Data...)
		if ev.NextPageTimestamp == nil || *ev.NextPageTimestamp <= from {
			return all
		}
		from = *ev.NextPageTimestamp
	}
}

// The fight's healers, by the log's role for them, with the gear they wore at the pull.
func healers(api, token, code string, fightID int, start, end float64) []Healer {
	var details struct {
		ReportData struct {
			Report struct {
				PlayerDetails struct {
					Data struct {
						PlayerDetails struct {
							Healers []struct {
								ID    int    `json:"id"`
								Type  string `json:"type"`
								Specs []struct {
									Spec string `json:"spec"`
								} `json:"specs"`
							} `json:"healers"`
						} `json:"playerDetails"`
					} `json:"data"`
				} `json:"playerDetails"`
			} `json:"report"`
		} `json:"reportData"`
	}
	if err := query(api, token, `query($c:String,$f:[Int]){reportData{report(code:$c){playerDetails(fightIDs:$f)}}}`,
		map[string]any{"c": code, "f": []int{fightID}}, &details); err != nil {
		fail("player details: " + err.Error())
	}
	var info struct {
		ReportData struct {
			Report struct {
				Events struct {
					Data []struct {
						SourceID int `json:"sourceID"`
						Gear     []struct {
							ID               int `json:"id"`
							PermanentEnchant int `json:"permanentEnchant"`
						} `json:"gear"`
					} `json:"data"`
				} `json:"events"`
			} `json:"report"`
		} `json:"reportData"`
	}
	if err := query(api, token, `query($c:String,$f:[Int],$s:Float,$e:Float){reportData{report(code:$c){
		events(fightIDs:$f,startTime:$s,endTime:$e,dataType:CombatantInfo,limit:1000){data}}}}`,
		map[string]any{"c": code, "f": []int{fightID}, "s": start, "e": end}, &info); err != nil {
		fail("combatant info: " + err.Error())
	}
	var out []Healer
	for _, h := range details.ReportData.Report.PlayerDetails.Data.PlayerDetails.Healers {
		healer := Healer{Player: h.ID, Class: h.Type}
		if len(h.Specs) > 0 {
			healer.Spec = h.Specs[0].Spec
		}
		for _, c := range info.ReportData.Report.Events.Data {
			if c.SourceID == h.ID {
				healer.Items, healer.Enchants = nil, nil
				for _, g := range c.Gear {
					healer.Items = append(healer.Items, g.ID)
					healer.Enchants = append(healer.Enchants, g.PermanentEnchant)
				}
			}
		}
		out = append(out, healer)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Player < out[j].Player })
	return out
}
