//go:build e2e

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
)

func init() {
	registerR4Case(r4Case{
		Name:  "outputs/merge-state-resolution",
		PRow:  "P06",
		DRows: []string{"D38"},
		Run:   r4MergeStateCaseResolution,
	})
}

const (
	r4MergeStateCaseID = "r4/outputs/merge-state-resolution"
	// r4MergeStateRule names R4's whole-identifier rule as it reaches this further sink: a Dispatch
	// log line no Design row lists.
	r4MergeStateRule    = "R4-merge-state-resolution"
	r4MergeStateMsg     = "merge state repository resolution failed"
	r4MergeStateStream  = "resolution_failed"
	r4MergeStateTable   = "merge_state_topic_record"
	r4MergeStateSession = "r4-f1-merge-state"
	r4MergeStateNumber  = "7"
)

// r4MergeStateListenerEnv turns on a listener's GitHub webhook route, beside which alone the
// listener runs its merge-state scan, the writer of topic records (cmd/listener main).
var r4MergeStateListenerEnv = []string{
	"ENVOY_WEBHOOKS=github",
	"ENVOY_GITHUB_WEBHOOK_SECRET=r4-f1-merge-state-webhook",
	"ENVOY_VERDICT_APP_ID=4242",
}

// r4MergeStateForms is the owner tokens the case seeds, one topic record each. A backslash is no
// character of a bucket key, so the listener stores no record for an owner that spells one: the
// literal form is left out here, and internal/mergestate's unit test holds it.
func r4MergeStateForms() []r4NativeOutputForm {
	return slices.DeleteFunc(r4NativeOutputForms("F1OWN", "F1OWNAA\rF1OWNBB"), func(form r4NativeOutputForm) bool {
		return form.name == "literal"
	})
}

// r4MergeStateRepo is form's repository token, its own so that the head's lines of two lone-CR
// owners, which both show the same words, still name their record.
func r4MergeStateRepo(form r4NativeOutputForm) string { return "f1-" + form.name }

// r4MergeStateTopics is the interest topics that make the listener write each form's topic record
// with the form's own tokens: the topic as the form spells it and, where the subject's spelling
// differs, the topic as the subject spells it, through which alone the listener finds the session
// subscribed (mergeStateSubscribers.Sessions). A row stores its topics sorted, and a CR or LF sorts
// before `_`, so the form's own spelling makes the record.
func r4MergeStateTopics(forms []r4NativeOutputForm) []string {
	var topics []string
	for _, form := range forms {
		for _, owner := range []string{form.value, contracts.SanitizeSubjectSegment(form.value)} {
			topic := contracts.GithubTopicPrefix + owner + "." + r4MergeStateRepo(form) + ".pr." + r4MergeStateNumber + ".>"
			if !slices.Contains(topics, topic) {
				topics = append(topics, topic)
			}
		}
	}
	return topics
}

// r4MergeStateSide is what one build showed: for each form, its first resolution failure line,
// that line's attributes and its topic record (obs), and every Dispatch line of the window.
type r4MergeStateSide struct {
	obs    map[string]r4Observation
	fields map[string]map[string]string
	record map[string]mergestate.Record
	lines  []string
}

// r4MergeStateCaseResolution drives Dispatch's merge-state reader to fail the resolution of topic
// records whose owner a session's stored interest topic spells, on B and the head: each owner
// token that holds a lone CR is shown as LoneCRWords in the line's repo and error, every other
// byte is B's, the records keep their tokens, and the head's lines show no seeded identifier.
func r4MergeStateCaseResolution(t *testing.T, h *identifierRefusalsHarness) {
	forms := r4MergeStateForms()
	var tokens []identifierSideTokenPair
	for _, form := range forms {
		if form.hasLoneCR {
			tokens = append(tokens, r4NativeLoneCRTokens("owner", form.value)...)
		}
	}
	h.Rig.protectTokens(tokens...)
	raw := r4ExpectsRaw(h)
	t.Logf("w-absent case=%s: W predates the merge-state reader, so the case runs no W", r4MergeStateCaseID)
	var base *r4MergeStateSide
	if identifierRunsBase(h) {
		b := r4MergeStateObserve(t, h, "B", h.Inputs.Base, forms)
		base = &b
	}
	head := r4MergeStateObserve(t, h, "H", h.Inputs.Head, forms)

	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			caseID := r4MergeStateCaseID + "/" + form.name
			kept := form.value + "/" + r4MergeStateRepo(form)
			if base != nil {
				r4MergeStateRequireLine(t, "B "+form.name, base.fields[form.name], kept)
			}
			if rec := head.record[form.name]; rec.Owner != form.value || rec.Repo != r4MergeStateRepo(form) || !rec.TopicOnly {
				t.Errorf("H %s topic record names %q/%q topic_only=%t, want its seeded tokens kept", form.name, rec.Owner, rec.Repo, rec.TopicOnly)
			}
			switch {
			case raw:
				for _, attr := range []string{"repo", "error"} {
					r4RequireRaw(t, "H "+form.name+" "+attr, r4MergeStateRule, base.fields[form.name][attr], head.fields[form.name][attr])
				}
			case form.hasLoneCR:
				r4MergeStateRequireLine(t, "H "+form.name, head.fields[form.name], r4NativeLoneCRWords+"/"+r4MergeStateRepo(form))
			default:
				r4MergeStateRequireLine(t, "H "+form.name, head.fields[form.name], kept)
			}
			if base == nil {
				r4NativeHeadUncompared(t, caseID, "W predates the merge-state reader and production mode runs no B")
				return
			}
			bObs := base.obs[form.name]
			_, bh := r4OutputsBackgroundConfigs(t, nil, &r4OutputsBackground{obs: bObs}, r4OutputsBackground{obs: head.obs[form.name]}, nil, nil)
			r4MergeStateRecordTimes(&bh, bObs, head.obs[form.name])
			if form.hasLoneCR {
				bh.Permitted = []r4PermittedTransform{
					{RuleID: r4MergeStateRule, Location: r4LogLocation(r4MergeStateStream, 0, "repo"), Kind: r4TransformWholeIdentifier, Slot: form.value},
					{RuleID: r4MergeStateRule, Location: r4LogLocation(r4MergeStateStream, 0, "error"), Kind: r4TransformWholeIdentifier, Slot: form.value},
				}
			}
			r4NativeAssertHead(t, raw, caseID, nil, &bObs, head.obs[form.name], r4ComparisonConfig{}, bh)
		})
	}
	var baseShown r4NativeShown
	if base != nil {
		baseShown.lines = base.lines
	}
	r4NativeAssertShown(t, raw, r4MergeStateCaseID, r4MergeStateRule, baseShown, r4NativeShown{lines: head.lines}, tokens, nil)
}

// r4MergeStateRequireLine holds a resolution failure line's attributes to shown, the repository
// the line names, which its error names too.
func r4MergeStateRequireLine(t *testing.T, what string, fields map[string]string, shown string) {
	t.Helper()
	wantError := "merge-state topic " + shown + " resolves to no installed repository"
	if fields["repo"] != shown || fields["error"] != wantError {
		t.Errorf("%s logged repo=%q error=%q, want repo %q and error %q", what, fields["repo"], fields["error"], shown, wantError)
	}
}

// r4MergeStateObserve starts a stack of input whose GitHub App is installed nowhere, so every topic
// record resolves to no installed repository, and whose listener runs the merge-state scan;
// registers one session to every form's topics through that listener; and waits for Dispatch's
// first resolution failure line of each form's record.
func r4MergeStateObserve(t *testing.T, h *identifierRefusalsHarness, role string, input identifierRoleInput, forms []r4NativeOutputForm) r4MergeStateSide {
	t.Helper()
	standIn := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			_, _ = io.WriteString(w, "[]")
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
	eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:            role + "-f1-merge-state",
		Input:           input,
		Rig:             h.Rig,
		NoListener:      true,
		CustomGitHubURL: standIn,
	})
	defer eph.stop(t)
	eph.Stack.Listener = startNativeListenerProcess(t, eph.Stack.Role, input, eph.DirectNATSURL, h.Rig, r4MergeStateListenerEnv...)

	start := time.Now().UTC()
	from := len(eph.Stack.Process.Output.String())
	ans := r4NativeRegisterSession(t, eph.Stack, r4MergeStateSession, map[string]any{"topics": r4MergeStateTopics(forms)})
	if ans.status != http.StatusOK {
		t.Fatalf("%s register the merge-state session: status=%d body=%s", role, ans.status, ans.body)
	}
	var lines []string
	firsts := map[string]string{}
	// The listener scans for subscribers every mergestate.ScanInterval and Dispatch reads due
	// records every mergestate.PassInterval.
	r4NativeWaitUntil(t, 2*time.Minute, role+" Dispatch's resolution failure of every form's topic record", func() bool {
		lines = strings.Split(eph.Stack.Process.Output.String()[from:], "\n")
		clear(firsts)
		for _, line := range lines {
			fields := parseSlogTextLine(line)
			if fields["msg"] != r4MergeStateMsg {
				continue
			}
			repo := fields["repo"][strings.LastIndexByte(fields["repo"], '/')+1:]
			if _, seen := firsts[repo]; !seen {
				firsts[repo] = line
			}
		}
		return len(firsts) == len(forms)
	})
	win := identifierTimeWindow{Start: start, End: time.Now().UTC()}

	side := r4MergeStateSide{obs: map[string]r4Observation{}, fields: map[string]map[string]string{}, record: map[string]mergestate.Record{}, lines: lines}
	for _, form := range forms {
		repo := r4MergeStateRepo(form)
		line, ok := firsts[repo]
		if !ok {
			t.Fatalf("%s logged no resolution failure naming repository %s", role, repo)
		}
		key := mergestate.Key(mergestate.PullRequest{Owner: form.value, Repo: repo, Number: r4MergeStateNumber, TopicOnly: true})
		raw := r4NativeGetKVBytes(t, eph.Stack.Probes.NATSJetStream, bus.MergeStateBucket, key)
		var rec mergestate.Record
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatalf("%s decode the topic record of %s: %v", role, form.name, err)
		}
		t.Logf("merge-state line role=%s form=%s: %s", role, form.name, r4MergeStateLoggedLine(line, forms))
		side.fields[form.name] = parseSlogTextLine(line)
		side.record[form.name] = rec
		side.obs[form.name] = r4Observation{
			Role:   role,
			Window: win,
			Logs:   map[string][]r4LogEntry{r4MergeStateStream: {r4OutputsLine(line, win)}},
			Tables: map[string][]r4TableRow{r4MergeStateTable: {{
				Key:     "form=" + form.name,
				Columns: r4NativeDecodeObject(t, role+" topic record of "+form.name, raw),
			}}},
		}
	}
	return side
}

// r4MergeStateHorizon is the furthest past its clock a time a topic record holds can be: the
// listener's interest, three scans on (mergestate's ScanInterval), the reader's next read, a
// ladder wait on (LadderWait), and a claim's end, a claim wait on (ClaimWait).
var r4MergeStateHorizon = max(3*mergestate.ScanInterval, mergestate.LadderWait, mergestate.ClaimWait)

// r4MergeStateTimeMembers are the members of a topic record and of the events, reads and claim it
// holds that hold a time as epoch milliseconds.
var r4MergeStateTimeMembers = []string{"next_read_at", "interest_until", "closed_at", "confirmed_at", "at", "until"}

// r4MergeStateRecordTimes binds, in cfg's comparison of left's topic records with right's, each
// time a record holds as epoch milliseconds (r4MergeStateTimeMembers) to its own side: a time its
// listener or reader took from its clock inside its side's window, or that clock plus at most
// r4MergeStateHorizon.
func r4MergeStateRecordTimes(cfg *r4ComparisonConfig, left, right r4Observation) {
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	inside := func(value any, win identifierTimeWindow) bool {
		number, ok := value.(json.Number)
		ms, err := number.Int64()
		at := time.UnixMilli(ms)
		return ok && err == nil && !at.Before(win.Start.Truncate(time.Millisecond)) && !at.After(win.End.Add(r4MergeStateHorizon))
	}
	bind := identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
		if inside(l, left.Window) && inside(r, right.Window) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "timestamp", Source: "epoch milliseconds of each side's own clock in its window, up to the record's longest wait past it"})
			return
		}
		res.differ(path+" epoch milliseconds outside its side's window and the record's longest wait past it",
			identifierGeneratedFact("timestamp", path, "epoch milliseconds outside its side's window and the record's longest wait past it", l, r))
	}}
	for _, row := range left.Tables[r4MergeStateTable] {
		var walk func(path string, node any)
		walk = func(path string, node any) {
			switch v := node.(type) {
			case map[string]any:
				for key, member := range v {
					if _, number := member.(json.Number); number && slices.Contains(r4MergeStateTimeMembers, key) {
						cfg.TableTimestamps[path+"."+key] = bind
						continue
					}
					walk(path+"."+key, member)
				}
			case []any:
				for index, element := range v {
					walk(fmt.Sprintf("%s[%d]", path, index), element)
				}
			}
		}
		walk("table:"+r4MergeStateTable+"["+row.Key+"]", row.Columns)
	}
}

// r4MergeStateLoggedLine is line as the run's own log may hold it: each seeded lone-CR owner, in the
// escaped spelling slog's text handler writes, replaced by a marker, so that log holds none of the
// identifiers the stop scan protects.
func r4MergeStateLoggedLine(line string, forms []r4NativeOutputForm) string {
	for _, form := range forms {
		if form.hasLoneCR {
			escaped := strconv.Quote(form.value)
			line = strings.ReplaceAll(line, escaped[1:len(escaped)-1], "<seeded lone-CR owner>")
		}
	}
	return line
}
