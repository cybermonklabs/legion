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

// The entries of the W-to-B list for main's d00d0711341df8d9c0551ca3261a506646c8ac75 (B'''), WB-81,
// WB-85 and WB-86. Each cite "at B" is a line of that commit.

// ---- WB-81: B records when an edit added a mention and who asked for a mention's Retry ----

// wtobWB81Columns is the column migration 20261222210717 adds to each table, nullable with no
// default (store/migrations/20261222210717_delivery_intents.up.sql:94,96 at B), which W's tables
// lack (0039_comment_mentions.up.sql:1-22 at W).
var wtobWB81Columns = map[string]string{"comment_mentions": "added_at", "comment_deliveries": "requested_by"}

// wtobWB81Retries are the routes of a mention's Retry (createCommentDelivery,
// api/comment_delivery.go:557-574 at B).
var wtobWB81Retries = []identifierWToBRouteKey{
	{http.MethodPost, "/api/v1/comments/{id}/deliveries"}, {http.MethodPost, "/api/v2/comments/{id}/deliveries"},
}

// wtobWB81Key is the row image names in table: a mention by its comment and target, an attempt also
// by its number.
func wtobWB81Key(table string, image map[string]any) string {
	key := wtobFxText(image["comment_id"]) + "\x00" + wtobFxText(image["target"])
	if table == "comment_deliveries" {
		key += "\x00" + wtobFxText(image["attempt"])
	}
	return key
}

// wtobWB81EditedAt is the added_at B writes on a mention of comment its window added: the edited_at
// the window's edit wrote on the comment, where the window changed the comment's edited_at
// (api/comment_actions.go:284-288,298-301 at B), and null where the window's create wrote the
// comment (api/comment_create.go:779-782 at B) or left its edited_at as it was.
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

// wtobWB81RetryActor is the actor B records for a Retry the shared agent token sent: the session
// the body's actor names, its id as sent, with that actor's origin; the token proves no session and
// names no owner or service (bearerSessionActor, api/server.go:2506-2572 at B). The cases send a
// Retry with that token alone, so another credential's actor is not read.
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

// wtobWB81RetryAttempt is the key of the attempt c's Retry opened or took: the attempt of the path's
// comment B's window added (openCommentDeliveryAttempt, api/comment_delivery.go:293-309 at B), or
// the one it found pending and took (take, :367-380), of the body's target where it names one.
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

// wtobWB81Image permits, on image of a table's row, B's column of migration 20261222210717 that W's
// image lacks, at the value predicted holds for the row (wtobWB81Key). W's image holding it, B's
// lacking it, or a row predicted names nothing for fails.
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

// wtobWB81Answer permits, in a window's before and after images of comment_mentions and
// comment_deliveries rows, B's added_at and requested_by, each predicted from the case: a mention
// found before the window or written by a create holds no added_at, and one the window's edit added
// holds the edit's edited_at; an attempt holds no requested_by but the one the window's Retry opened
// or took, which holds the Retry's actor (claimCommentDeliveryAttempt, api/comment_delivery.go:315
// at B).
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

// wtobWB81Observation permits, on the comment_mentions and comment_deliveries rows an R4
// observation reads back itself (r4NativeCaptureAttemptSet's attempts among them), B's added_at and
// requested_by as wtobWB81Answer predicts them for the window that wrote each row: a mention one of
// the observation's answers added by an edit holds that edit's edited_at, and an attempt one of its
// answers' Retries opened or took holds that Retry's actor; every other row read back holds null,
// as its comment's create wrote it.
func wtobWB81Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	written := map[string]map[string]any{"comment_mentions": {}, "comment_deliveries": {}}
	for _, name := range slices.Sorted(maps.Keys(c.B.Answers)) {
		answer, ok := identifierWToBObservationAnswer(*c, name)
		if !ok {
			continue
		}
		_, b, ok := wtobFxObserved(&answer)
		if !ok {
			continue
		}
		for _, row := range b.Tables["comment_mentions"] {
			if after := wtobFxImage(row, "after"); after != nil && wtobFxImage(row, "before") == nil {
				edited, err := wtobWB81EditedAt(b, wtobFxText(after["comment_id"]))
				if err != nil {
					return err
				}
				written["comment_mentions"][wtobWB81Key("comment_mentions", after)] = edited
			}
		}
		if wtobOnRoutes(&answer, wtobWB81Retries) && wtobFxSucceeded(answer.B) && len(b.Tables["comment_deliveries"]) > 0 {
			key, err := wtobWB81RetryAttempt(&answer, b)
			if err != nil {
				return err
			}
			actor, err := wtobWB81RetryActor(answer.Request)
			if err != nil {
				return err
			}
			written["comment_deliveries"][key] = actor
		}
	}
	for _, table := range slices.Sorted(maps.Keys(wtobWB81Columns)) {
		predicted := map[string]any{}
		for _, row := range c.B.Tables[table] {
			if wtobFxOperation(row) != "" {
				continue
			}
			key := wtobWB81Key(table, row.Columns)
			predicted[key] = written[table][key]
		}
		if len(predicted) > 0 {
			out.Paths = append(out.Paths, wtobFxPath("WB-81", "table:"+table+"[*]", wtobWB81Image(table, "found", predicted)))
		}
	}
	return nil
}

// ---- WB-85: B publishes its GitHub API use on the notification stream ----

// identifierGitHubRatePrefix begins the subject of every github_rate message
// (contracts.GithubRateTopicPrefix, internal/contracts/github_rate.go:17 at B).
const identifierGitHubRatePrefix = "notifications.envoy.github_rate."

// identifierGitHubRatePayload is what WB-85 reads of a github_rate message's payload
// (githubrateevents.Payload, packages/envoy/githubrateevents/githubrateevents.go:129-147 at B).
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

// identifierHarnessHost is the host name every stack's Dispatch process runs on, the harness's own,
// read as B names its process's host (githubrate.ProcessName, packages/envoy/githubrate/process.go:11-17
// at B): unknown-host where it cannot be read.
var identifierHarnessHost = sync.OnceValue(func() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "unknown-host"
	}
	return host
})

// identifierPodDeployment is the deployment B names for a process on host pod: the name less a
// ReplicaSet's template hash and its pod suffix, <deployment>-<5 to 10 lowercase letters or
// digits>-<5 of them>, and any other name whole (PodDeployment,
// packages/envoy/githubrateevents/githubrateevents.go:69-88 at B).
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

// identifierGitHubRateSubject is the subject of p's scope (contracts.GithubRateSubject,
// internal/contracts/github_rate.go:33-41 at B): the none scope's on Dispatch, an App's on its id,
// an installation's on its account. The scope ids are decimal and an account is a GitHub login,
// letters, digits and hyphens, which the subject's sanitizer leaves as they are.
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

// identifierGitHubRateMessage holds call, a message on subject under identifierGitHubRatePrefix in
// a window win of a side whose stack launched the Dispatch processes pids, to WB-85: its envelope's
// source is dispatch; its payload's process is one of those processes on the harness's host, of
// Dispatch, on that host's deployment; its source_event_id and dedupe_key are both the message id
// github-rate.dispatch.<deployment>.<process>.<started, Unix ns>.<scope kind>.<scope id>.<seq>
// its payload makes (MessageID, packages/envoy/githubrateevents/githubrateevents.go:152-155 at B);
// its subject is its scope's; and its read_at is a whole minute no later than the window's end,
// or, leaving, a time inside the window, as a stop reads it (stop, :369-372). It answers the
// message's scope sequence, its process's start and its scope, and its seq.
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

// identifierGitHubRateMessages holds each message of d's notifications on a subject under
// identifierGitHubRatePrefix to WB-85 (identifierGitHubRateMessage), against the Dispatch processes
// d's stack launched, and each scope sequence of one process to a seq that rises by one from
// message to message. It answers the indexes of the messages it holds, or none and why each failed.
// A window that names no process its stack launched fails each such message.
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

// identifierGitHubRateOwnTakeOuts are, in a B-to-H comparison of deltas, each side's github_rate
// messages taken out of that side alone, each held to WB-85 against the side's own processes, so
// none pairs across: each build's minutes and stops fall where its own process's do. A side whose
// messages fail keeps them, and each failure is a difference.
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

// wtobWB85Answer takes B's github_rate messages out of B's notifications and its stream head's
// count, each held to WB-85 (identifierGitHubRateMessages); W publishes none.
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

// ---- WB-86: B counts its github_rate publications on /metrics ----

// wtobWB86Family is the counter B registers at its start with one series for each result of a
// github_rate publish, each declared at 0 (newGitHubRatePublications,
// cmd/dispatch/githubrate_events.go:50-64 at B, called at cmd/dispatch/startup_services.go:250;
// Counter.Declare, packages/envoy/internal/metrics/metrics.go:111).
const wtobWB86Family = "envoy_dispatch_github_rate_publications_total"

var (
	wtobWB86Results  = []string{"stored", "duplicate", "failed"}
	wtobWB86Families = []wtobFxMetricFamily{{name: wtobWB86Family, labels: map[string]func(string) bool{"result": wtobFxOneOf(wtobWB86Results...)}}}
)

// wtobWB86Series reports whether series is one of the family's three series as a scrape names it.
func wtobWB86Series(series string) bool {
	return slices.ContainsFunc(wtobWB86Results, func(result string) bool { return series == wtobWB86Family+`{result="`+result+`"}` })
}

// wtobWB86Counts holds a B-to-H pair of one of the family's series, each side's to a whole number of
// 0 or more on its own side: each process counts its own publications, which its own minutes and
// stops decide.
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

// wtobWB86Observation takes B's three series out of a metrics scrape where W's holds none of the
// family, each present once with its one result label and a whole number of 0 or more.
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
