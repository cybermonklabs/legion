package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var wtobWB81Columns = map[string]string{"comment_mentions": "added_at", "comment_deliveries": "requested_by"}

var wtobWB81Retries = []identifierWToBRouteKey{
	{http.MethodPost, "/api/v1/comments/{id}/deliveries"}, {http.MethodPost, "/api/v2/comments/{id}/deliveries"},
}

func wtobWB81Key(table string, image map[string]any) string {
	key := wtobFxText(image["comment_id"]) + "\x00" + wtobFxText(image["target"])
	if table == "comment_deliveries" {
		key += "\x00" + wtobFxText(image["attempt"])
	}
	return key
}

func wtobWB81EditedAt(d *identifierRequestEffectDelta, comment string) (any, error) {
	for _, row := range d.Tables["comments"] {
		after := wtobFxImage(row, "after")
		if after == nil || wtobFxText(after["id"]) != comment {
			continue
		}
		before := wtobFxImage(row, "before")
		if before != nil && after["edited_at"] != nil && !jsonEqualExact(before["edited_at"], after["edited_at"]) {
			return after["edited_at"], nil
		}
		return nil, nil
	}
	return nil, fmt.Errorf("B's window added a mention of comment %s and holds no row of that comment, whose create or edit wrote the mention", comment)
}

func wtobWB81RetryActor(req identifierWToBRequest) (map[string]any, error) {
	if req.Credential != credSharedAgent {
		return nil, fmt.Errorf("WB-81 reads the actor of a Retry the shared agent token sent, not of a %q credential's", req.Credential)
	}
	session := wtobFxBodySession(req.Body)
	if strings.TrimSpace(session) == "" {
		return nil, errors.New("the Retry's body names no session, which B refuses")
	}
	actor := map[string]any{"kind": "session", "id": session}
	origin, err := wtobFxBodyOrigin(req.Body)
	if err != nil {
		return nil, err
	}
	if origin != nil {
		actor["origin"] = origin
	}
	return actor, nil
}

func wtobWB81RetryAttempt(c *identifierWToBCase, d *identifierRequestEffectDelta) (string, error) {
	comment, _ := wtobFxParam(c.Request, "id")
	var body struct {
		Target *string `json:"target"`
	}
	_ = json.Unmarshal(c.Request.Body, &body)
	var keys []string
	for _, row := range d.Tables["comment_deliveries"] {
		before, after := wtobFxImage(row, "before"), wtobFxImage(row, "after")
		switch {
		case after == nil || wtobFxText(after["comment_id"]) != comment:
		case body.Target != nil && wtobFxText(after["target"]) != *body.Target:
		case before == nil || wtobFxText(before["state"]) == "pending":
			keys = append(keys, wtobWB81Key("comment_deliveries", after))
		}
	}
	if len(keys) != 1 {
		return "", fmt.Errorf("B's Retry of comment %s opened or took %d attempts, where it opens or takes one", comment, len(keys))
	}
	return keys[0], nil
}

func wtobWB81Image(table, image string, predicted map[string]any) func(left, right any) (any, any, bool, error) {
	column := wtobWB81Columns[table]
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		if _, wHas := l[column]; wHas {
			return nil, nil, false, fmt.Errorf("W's %s row holds %s, a column W's schema lacks", table, column)
		}
		v, bHas := r[column]
		if !bHas {
			return nil, nil, false, fmt.Errorf("B's %s row lacks %s, a column B's schema adds", table, column)
		}
		want, known := predicted[wtobWB81Key(table, r)]
		if !known {
			return nil, nil, false, fmt.Errorf("B's %s %s image is of no row of the window", table, image)
		}
		if !jsonEqualExact(v, want) {
			return nil, nil, false, fmt.Errorf("B's %s.%s is %s, where WB-81 predicts %s", table, column, wtobFxShownJSON(v), wtobFxShownJSON(want))
		}
		o := maps.Clone(r)
		delete(o, column)
		return left, o, false, nil
	}
}

func wtobWB81Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	_, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	retried, actor := "", map[string]any(nil)
	if wtobOnRoutes(c, wtobWB81Retries) && wtobFxSucceeded(c.B) && len(b.Tables["comment_deliveries"]) > 0 {
		var err error
		if retried, err = wtobWB81RetryAttempt(c, b); err != nil {
			return err
		}
		if actor, err = wtobWB81RetryActor(c.Request); err != nil {
			return err
		}
	}
	for _, table := range slices.Sorted(maps.Keys(wtobWB81Columns)) {
		predicted := map[string]map[string]any{"before": {}, "after": {}}
		for _, row := range b.Tables[table] {
			before, after := wtobFxImage(row, "before"), wtobFxImage(row, "after")
			if before != nil {
				predicted["before"][wtobWB81Key(table, before)] = nil
			}
			if after == nil {
				continue
			}
			key := wtobWB81Key(table, after)
			var want any
			switch {
			case table == "comment_mentions" && before == nil:
				edited, err := wtobWB81EditedAt(b, wtobFxText(after["comment_id"]))
				if err != nil {
					return err
				}
				want = edited
			case table == "comment_deliveries" && key == retried:
				want = actor
			}
			predicted["after"][key] = want
		}
		for _, image := range []string{"before", "after"} {
			if len(predicted[image]) > 0 {
				out.Paths = append(out.Paths, wtobFxPath("WB-81", "table:"+table+"[*]."+image, wtobWB81Image(table, image, predicted[image])))
			}
		}
	}
	return nil
}

func wtobWB81Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

const identifierGitHubRatePrefix = "notifications.envoy.github_rate."

type identifierGitHubRatePayload struct {
	ScopeKind        string    `json:"scope_kind"`
	ScopeID          string    `json:"scope_id"`
	Account          string    `json:"account"`
	Deployment       string    `json:"deployment"`
	Program          string    `json:"program"`
	Process          string    `json:"process"`
	ProcessStartedAt time.Time `json:"process_started_at"`
	Seq              int64     `json:"seq"`
	ReadAt           time.Time `json:"read_at"`
	Leaving          bool      `json:"leaving"`
}

var identifierHarnessHost = sync.OnceValue(func() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "unknown-host"
	}
	return host
})

func identifierPodDeployment(pod string) string {
	parts := strings.Split(pod, "-")
	if len(parts) < 3 {
		return pod
	}
	lowerAlnum := func(s string) bool {
		return strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789") == ""
	}
	hash, suffix := parts[len(parts)-2], parts[len(parts)-1]
	if len(suffix) != 5 || len(hash) < 5 || len(hash) > 10 || !lowerAlnum(hash) || !lowerAlnum(suffix) {
		return pod
	}
	return strings.Join(parts[:len(parts)-2], "-")
}

func identifierGitHubRateSubject(p identifierGitHubRatePayload) (string, error) {
	decimal := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	switch p.ScopeKind {
	case "none":
		if p.ScopeID != "dispatch" {
			return "", fmt.Errorf("its none scope names %q, not dispatch", p.ScopeID)
		}
		return identifierGitHubRatePrefix + "_none.dispatch", nil
	case "app":
		if !decimal(p.ScopeID) {
			return "", fmt.Errorf("its App scope names %q, no App id", p.ScopeID)
		}
		return identifierGitHubRatePrefix + "_app." + p.ScopeID, nil
	case "installation":
		login := strings.Trim(p.Account, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") == ""
		if !decimal(p.ScopeID) || p.Account == "" || !login {
			return "", fmt.Errorf("its installation scope names %q on account %q, no installation on a GitHub login", p.ScopeID, p.Account)
		}
		return identifierGitHubRatePrefix + p.Account + "._", nil
	}
	return "", fmt.Errorf("its scope kind %q is none of none, app and installation", p.ScopeKind)
}

func identifierGitHubRateMessage(call map[string]any, subject string, pids []int, win identifierTimeWindow) (string, int64, error) {
	envelope := identifierPublishEnvelope(call)
	if envelope == nil {
		return "", 0, errors.New("its data is no JSON envelope")
	}
	if source := envelope["source"]; source != "dispatch" {
		return "", 0, fmt.Errorf("its envelope's source is %s, not dispatch", wtobFxShownJSON(source))
	}
	text, _ := envelope["payload"].(string)
	var p identifierGitHubRatePayload
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		return "", 0, fmt.Errorf("its payload is no github_rate payload: %v", err)
	}
	host := identifierHarnessHost()
	pidText, onHost := strings.CutPrefix(p.Process, host+"/")
	pid, err := strconv.Atoi(pidText)
	switch {
	case !onHost || err != nil || pid <= 0 || strconv.Itoa(pid) != pidText:
		return "", 0, fmt.Errorf("its payload's process %q is no <host>/<pid> on the harness's host %s", p.Process, host)
	case !slices.Contains(pids, pid):
		return "", 0, fmt.Errorf("its payload's process %q is no Dispatch process its side's stack launched (pids %v)", p.Process, pids)
	}
	deployment := identifierPodDeployment(host)
	if p.Program != "dispatch" || p.Deployment != deployment {
		return "", 0, fmt.Errorf("its payload names program %q on deployment %q, where Dispatch on %s names dispatch on %s", p.Program, p.Deployment, host, deployment)
	}
	started := strconv.FormatInt(p.ProcessStartedAt.UnixNano(), 10)
	id := "github-rate.dispatch." + deployment + "." + p.Process + "." + started + "." + p.ScopeKind + "." + p.ScopeID + "." + strconv.FormatInt(p.Seq, 10)
	if envelope["source_event_id"] != id || envelope["dedupe_key"] != id {
		return "", 0, fmt.Errorf("its source_event_id %s and dedupe_key %s are not the message id %s its payload makes",
			wtobFxShownJSON(envelope["source_event_id"]), wtobFxShownJSON(envelope["dedupe_key"]), id)
	}
	want, err := identifierGitHubRateSubject(p)
	if err != nil {
		return "", 0, err
	}
	if subject != want {
		return "", 0, fmt.Errorf("its subject is not its scope's %s", want)
	}
	switch {
	case p.ReadAt.IsZero():
		return "", 0, errors.New("its payload holds no read_at")
	case p.Leaving && (p.ReadAt.Before(win.Start) || p.ReadAt.After(win.End)):
		return "", 0, fmt.Errorf("its leaving read_at %s is not inside the window, from %s to %s, where its process stopped",
			p.ReadAt.Format(time.RFC3339Nano), win.Start.Format(time.RFC3339Nano), win.End.Format(time.RFC3339Nano))
	case !p.Leaving && (!p.ReadAt.Equal(p.ReadAt.Truncate(time.Minute)) || p.ReadAt.After(win.End)):
		return "", 0, fmt.Errorf("its read_at %s is no whole minute at or before the window's end %s", p.ReadAt.Format(time.RFC3339Nano), win.End.Format(time.RFC3339Nano))
	}
	return p.Process + "." + started + "." + p.ScopeKind + "." + p.ScopeID, p.Seq, nil
}

func identifierGitHubRateMessages(d *identifierRequestEffectDelta) (held []int, problems []string) {
	type place struct {
		at  int
		seq int64
	}
	sequences := map[string][]place{}
	for i, call := range d.Calls["nats"] {
		subject, _ := call["subject"].(string)
		if !strings.HasPrefix(subject, identifierGitHubRatePrefix) {
			continue
		}
		if len(d.DispatchPIDs) == 0 {
			problems = append(problems, fmt.Sprintf("nats call %d on %s: the window names no Dispatch process its stack launched, so its process is not read", i, subject))
			continue
		}
		sequence, seq, err := identifierGitHubRateMessage(call, subject, d.DispatchPIDs, d.Window)
		if err != nil {
			problems = append(problems, fmt.Sprintf("nats call %d on %s: %v", i, subject, err))
			continue
		}
		sequences[sequence] = append(sequences[sequence], place{i, seq})
		held = append(held, i)
	}
	for _, sequence := range slices.Sorted(maps.Keys(sequences)) {
		places := sequences[sequence]
		for j := 1; j < len(places); j++ {
			if places[j].seq != places[j-1].seq+1 {
				problems = append(problems, fmt.Sprintf("nats call %d: seq %d of %s follows seq %d inside the window", places[j].at, places[j].seq, sequence, places[j-1].seq))
			}
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}
	return held, nil
}

func identifierGitHubRateOwnTakeOuts(mode identifierComparisonMode, deltas [2]*identifierRequestEffectDelta, res *identifierComparisonResult) []identifierWToBTakeOut {
	if mode != compareBToH {
		return nil
	}
	var out []identifierWToBTakeOut
	for side, d := range deltas {
		held, problems := identifierGitHubRateMessages(d)
		for _, problem := range problems {
			res.Differences = append(res.Differences, fmt.Sprintf("WB-85 %s github_rate message: %s", [2]string{"left", "right"}[side], problem))
		}
		if len(held) > 0 {
			out = append(out, wtobFxTakeCalls("WB-85", "the side's own github_rate messages", side, "nats", held, d, "nats_stream_head"))
		}
	}
	return out
}

func wtobWB85Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	for i, call := range w.Calls["nats"] {
		if subject, _ := call["subject"].(string); strings.HasPrefix(subject, identifierGitHubRatePrefix) {
			return fmt.Errorf("W's nats call %d on %s is a github_rate message, which W publishes none of", i, subject)
		}
	}
	held, problems := identifierGitHubRateMessages(b)
	if len(problems) > 0 {
		return errors.New("B's " + strings.Join(problems, "; B's "))
	}
	if len(held) > 0 {
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-85", "B's own github_rate messages", 1, "nats", held, b, "nats_stream_head"))
	}
	return nil
}

func wtobWB85Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

const wtobWB86Family = "envoy_dispatch_github_rate_publications_total"

var (
	wtobWB86Results  = []string{"stored", "duplicate", "failed"}
	wtobWB86Families = []wtobFxMetricFamily{{name: wtobWB86Family, labels: map[string]func(string) bool{"result": wtobFxOneOf(wtobWB86Results...)}}}
)

func wtobWB86Series(series string) bool {
	return slices.ContainsFunc(wtobWB86Results, func(result string) bool { return series == wtobWB86Family+`{result="`+result+`"}` })
}

func wtobWB86Counts(left, right string) error {
	for side, value := range [2]string{left, right} {
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n != math.Trunc(n) {
			return fmt.Errorf("WB-86: %s's count %q is no whole number of 0 or more", [2]string{"left", "right"}[side], value)
		}
	}
	return nil
}

func wtobWB86Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB86Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	shape := wtobFxMetricShape(wtobWB86Families)
	return wtobFxMetricTakeOut(c, out, "WB-86", "B's counts of its github_rate publications", wtobWB86Families, func(samples map[string]wtobFxMetricSample) error {
		if err := shape(samples); err != nil {
			return err
		}
		for _, result := range wtobWB86Results {
			if !slices.ContainsFunc(slices.Collect(maps.Values(samples)), func(s wtobFxMetricSample) bool { return s.labels["result"] == result }) {
				return fmt.Errorf("B's scrape lacks %s{result=%q}, a series B declares at its start", wtobWB86Family, result)
			}
		}
		return nil
	})
}
