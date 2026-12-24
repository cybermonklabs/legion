package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var wtobWB67Columns = []string{"shared_until", "shared_until_writes", "revision"}

func wtobWB67Row(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	for _, name := range []string{"before", "after"} {
		image, _ := l[name].(map[string]any)
		for _, column := range wtobWB67Columns {
			if _, wHas := image[column]; wHas {
				return nil, nil, false, fmt.Errorf("W's github_rate_limits row holds %s, a column W's schema lacks", column)
			}
		}
	}
	before, _ := r["before"].(map[string]any)
	after, _ := r["after"].(map[string]any)
	if err := wtobWB67Write(before, after); err != nil {
		return nil, nil, false, err
	}
	o := maps.Clone(r)
	for name, image := range map[string]map[string]any{"before": before, "after": after} {
		if image != nil {
			o[name] = wtobWithout(image, wtobWB67Columns...)
		}
	}
	return left, o, false, nil
}

func wtobWB67Write(before, after map[string]any) error {
	for _, image := range []map[string]any{before, after} {
		for _, column := range wtobWB67Columns {
			if _, has := image[column]; image != nil && !has {
				return fmt.Errorf("B's github_rate_limits row lacks %s, a column B's schema adds", column)
			}
		}
	}
	if after == nil {
		return nil
	}
	revision, ok := wtobFxInt(after["revision"])
	if !ok || revision <= 0 {
		return fmt.Errorf("B's github_rate_limits revision %s is no positive integer, which the table's sequence gives every write", wtobFxShownJSON(after["revision"]))
	}
	writes, written := wtobFxInt(after["shared_until_writes"])
	if before == nil {
		if after["shared_until"] != nil {
			return fmt.Errorf("B's github_rate_limits row the window inserted holds shared_until %s, where Record inserts none", wtobFxShownJSON(after["shared_until"]))
		}
		if !written || writes != 1 {
			return fmt.Errorf("B's github_rate_limits row the window inserted holds shared_until_writes %s, where Record inserts 1", wtobFxShownJSON(after["shared_until_writes"]))
		}
		return nil
	}
	if was, ok := wtobFxInt(before["revision"]); ok && revision <= was {
		return fmt.Errorf("B's github_rate_limits revision %d is not above its before's %d, where every write takes the sequence's next", revision, was)
	}
	prior, _ := wtobFxInt(before["shared_until_writes"])
	if !written || writes != prior+1 {
		return fmt.Errorf("B's github_rate_limits shared_until_writes %s is not one more than its before's %s, the window's one Record",
			wtobFxShownJSON(after["shared_until_writes"]), wtobFxShownJSON(before["shared_until_writes"]))
	}
	until, uok := wtobFxTime(after["until"])
	priorUntil, pok := wtobFxTime(before["until"])
	shared, sok := wtobFxTime(after["shared_until"])
	if !uok || !pok || !sok {
		return fmt.Errorf("B's github_rate_limits until %s, its before's %s or shared_until %s is no time",
			wtobFxShownJSON(after["until"]), wtobFxShownJSON(before["until"]), wtobFxShownJSON(after["shared_until"]))
	}
	end := priorUntil
	if before["shared_until"] != nil {
		if end, ok = wtobFxTime(before["shared_until"]); !ok {
			return fmt.Errorf("B's github_rate_limits before shared_until %s is no time", wtobFxShownJSON(before["shared_until"]))
		}
	}
	later := func(a, b time.Time) time.Time {
		if b.After(a) {
			return b
		}
		return a
	}
	switch {
	case until.After(priorUntil) || before["shared_until"] == nil:
		if want := later(end, until); !shared.Equal(want) {
			return fmt.Errorf("B's github_rate_limits shared_until %s is not %s, the later of its before's shared end and the limit's end", wtobFxText(after["shared_until"]), want.Format(time.RFC3339Nano))
		}
	case shared.Before(end) || shared.After(later(end, until)):
		return fmt.Errorf("B's github_rate_limits shared_until %s is outside its before's shared end %s to its until %s", wtobFxText(after["shared_until"]), end.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	}
	return nil
}

func wtobWB67Stamped(rows []r4TableRow) bool {
	return slices.ContainsFunc(rows, func(row r4TableRow) bool {
		for _, name := range []string{"before", "after"} {
			image := wtobFxImage(row, name)
			if slices.ContainsFunc(wtobWB67Columns, func(column string) bool { _, has := image[column]; return has }) {
				return true
			}
		}
		return false
	})
}

func wtobWB67Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if _, b, ok := wtobFxObserved(c); ok && wtobWB67Stamped(b.Tables["github_rate_limits"]) {
		out.Paths = append(out.Paths, wtobFxPath("WB-67", "table:github_rate_limits[*]", wtobWB67Row))
	}
	return nil
}

func wtobWB67Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if wtobWB67Stamped(c.B.Tables["github_rate_limits"]) {
		out.Paths = append(out.Paths, wtobFxPath("WB-67", "table:github_rate_limits[*]", wtobWB67Row))
	}
	return nil
}

func wtobWB68Mint(c *identifierWToBCase) []any {
	var body struct {
		Projects []string `json:"projects"`
	}
	_ = json.Unmarshal(c.Request.Body, &body)
	out := []any{}
	for _, project := range slices.Compact(slices.Sorted(slices.Values(body.Projects))) {
		out = append(out, project)
	}
	return out
}

func wtobWB68Body(mint []any) func(left, right any) (any, any, bool, error) {
	var strip func(l, r any, root bool) (any, error)
	strip = func(l, r any, root bool) (any, error) {
		switch rv := r.(type) {
		case map[string]any:
			lv, _ := l.(map[string]any)
			if lv == nil {
				return r, nil
			}
			o := maps.Clone(rv)
			if projects, bHas := rv["projects"]; bHas && rv["prefix"] != nil {
				if _, wHas := lv["projects"]; wHas {
					return nil, errors.New("W's token carries projects, which W's answers never carry")
				}
				want, from := []any{}, "the case's mints name none"
				if root && mint != nil {
					want, from = mint, "its mint's body names "+wtobFxShownJSON(mint)
				}
				if !jsonEqualExact(projects, want) {
					return nil, fmt.Errorf("B's token lists projects %s, where %s", wtobFxShownJSON(projects), from)
				}
				delete(o, "projects")
			}
			for _, k := range slices.Sorted(maps.Keys(o)) {
				le, ok := lv[k]
				if !ok {
					continue
				}
				e, err := strip(le, o[k], false)
				if err != nil {
					return nil, err
				}
				o[k] = e
			}
			return o, nil
		case []any:
			la, _ := l.([]any)
			if len(la) != len(rv) {
				return r, nil
			}
			o := make([]any, len(rv))
			for i := range rv {
				e, err := strip(la[i], rv[i], false)
				if err != nil {
					return nil, err
				}
				o[i] = e
			}
			return o, nil
		}
		return r, nil
	}
	return func(left, right any) (any, any, bool, error) {
		o, err := strip(left, right, true)
		if err != nil {
			return nil, nil, false, err
		}
		return left, o, false, nil
	}
}

func wtobWB68Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	answer := c.B
	if strings.EqualFold(c.Request.Method, http.MethodHead) && answer.PairedGET != nil {
		answer = *answer.PairedGET
	}
	if !wtobWB55Route(c.Request.Pattern) || !wtobFxSucceeded(answer) || len(answer.Body) == 0 {
		return nil
	}
	var mint []any
	if strings.EqualFold(c.Request.Method, http.MethodPost) && slices.Contains(wtobWB55Prefixes, c.Request.Pattern) {
		mint = wtobWB68Mint(c)
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-68", "$", wtobWB68Body(mint)))
	if key, w, b, ok := wtobKeyRows(c); ok && w["response"] != nil && b["response"] != nil {
		out.Paths = append(out.Paths, wtobFxPath("WB-68", wtobKeyPath(key, "response"), wtobWB68Stored(mint)))
	}
	return nil
}

func wtobWB68Stored(mint []any) func(left, right any) (any, any, bool, error) {
	body := wtobWB68Body(mint)
	return func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		raw, isRaw := identifierEffectBytes(r["raw"])
		token, _ := r["json"].(map[string]any)
		if !isRaw || token == nil || l["json"] == nil {
			return left, right, false, nil
		}
		if _, held := token["projects"]; !held {
			return left, right, false, nil
		}
		_, stripped, _, err := body(l["json"], token)
		if err != nil {
			return nil, nil, false, fmt.Errorf("B's stored answer: %w", err)
		}
		if raw, _, err = identifierCutMember(slices.Clone(raw), "$.projects"); err != nil {
			return nil, nil, false, fmt.Errorf("B's stored answer: %w", err)
		}
		o := maps.Clone(r)
		o["json"], o["raw"] = stripped, identifierRawJSONBytes(raw)
		return left, o, false, nil
	}
}

func wtobWB68Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobWB71Routes = []string{"/api/v1/issues/{key}/role-holders", "/api/v2/issues/{key}/role-holder-set", "/api/v2/issues/{key}/role-holder-session-set"}

func wtobWB71Proven(c *identifierWToBCase) (proven, ok bool) {
	switch c.Request.Credential {
	case credSharedAgent, credUnauthenticated:
		return false, true
	case credBrokerPerson:
		return true, strings.HasPrefix(c.Request.ProvedSession, "legion-daemon:")
	}
	return false, false
}

func wtobWB71Image(want bool) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		if _, wHas := l["daemon_proven"]; wHas {
			return nil, nil, false, errors.New("W's issue_role_session_holders row holds daemon_proven, a column W's schema lacks")
		}
		v, bHas := r["daemon_proven"]
		if !bHas {
			return nil, nil, false, errors.New("B's issue_role_session_holders row lacks daemon_proven, a column B's schema adds")
		}
		if v != any(want) {
			return nil, nil, false, fmt.Errorf("B's issue_role_session_holders daemon_proven is %s, where the request's credential proves %t", wtobFxShownJSON(v), want)
		}
		return left, wtobWithout(r, "daemon_proven"), false, nil
	}
}

func wtobWB71Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	_, b, observed := wtobFxObserved(c)
	if !observed || !identifierWToBRoute(c, http.MethodPut, wtobWB71Routes...) {
		return nil
	}
	rows := b.Tables["issue_role_session_holders"]
	if !slices.ContainsFunc(rows, func(row r4TableRow) bool {
		_, has := wtobFxImage(row, "after")["daemon_proven"]
		_, had := wtobFxImage(row, "before")["daemon_proven"]
		return has || had
	}) {
		return nil
	}
	proven, ok := wtobWB71Proven(c)
	if !ok {
		return fmt.Errorf("WB-71 states no proof for a %s credential proving %q", c.Request.Credential, c.Request.ProvedSession)
	}
	wtobFxRowPaths(out, "WB-71", "issue_role_session_holders", rows, wtobWB71Image(proven))
	return nil
}

func wtobWB71Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobWB72Passes = []string{"version-counts-fill", "decisions-phase-1", "parent-status-repair"}

func wtobWB72Rows(rows []r4TableRow, own string, launched int, window identifierTimeWindow) error {
	if launched == 0 {
		return errors.New("B's window holds release_pass_receipts rows, where it launched no process whose boot records one")
	}
	for _, row := range rows {
		after := wtobFxImage(row, "after")
		if after == nil {
			return fmt.Errorf("B's release_pass_receipts row %s was %s, where a boot only upserts a receipt", row.Key, wtobFxOperation(row))
		}
		if build := wtobFxText(after["build"]); build != own {
			return fmt.Errorf("B's release_pass_receipts row %s names build %s, not %s, the build of B's own stack", row.Key, build, own)
		}
		if pass := wtobFxText(after["pass"]); !slices.Contains(wtobWB72Passes, pass) {
			return fmt.Errorf("B's release_pass_receipts row %s names pass %s, which a boot does not record", row.Key, pass)
		}
		if before := wtobFxImage(row, "before"); before != nil {
			for _, column := range sortedMapKeys(before, after) {
				if column != "completed_at" && !jsonEqualExact(before[column], after[column]) {
					return fmt.Errorf("B's release_pass_receipts row %s changed %s, where a boot's upsert moves completed_at alone", row.Key, column)
				}
			}
		}
		at, ok := wtobFxTime(after["completed_at"])
		if !ok || at.Before(window.Start.Truncate(time.Microsecond)) || at.After(window.End) {
			return fmt.Errorf("B's release_pass_receipts row %s completed_at %s is outside the window", row.Key, wtobFxShownJSON(after["completed_at"]))
		}
	}
	return nil
}

func wtobWB72Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok || len(b.Tables["release_pass_receipts"]) == 0 {
		return nil
	}
	if _, wHas := w.Tables["release_pass_receipts"]; wHas {
		return errors.New("W's window holds release_pass_receipts, a table W's schema lacks")
	}
	if err := wtobWB72Rows(b.Tables["release_pass_receipts"], cmp.Or(c.B.BuildCommit, b.BuildCommit), b.Launched, b.Window); err != nil {
		return err
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-72", Source: "the release pass receipts of the boot of a process the window launched", Side: 1,
		Table: "release_pass_receipts", WholeTable: true})
	return nil
}

func wtobWB72Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

type identifierWToBRoleClaim struct {
	ClaimedAt   int64
	HolderEpoch uint64
}

func identifierRoleClaimOf(raw []byte) (identifierWToBRoleClaim, error) {
	var record struct {
		ClaimedAt    int64  `json:"claimed_at"`
		GrantID      string `json:"grant_id"`
		BoundEpoch   uint64 `json:"holder_epoch"`
		BoundGrantID string `json:"holder_epoch_grant_id"`
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return identifierWToBRoleClaim{}, err
	}
	return identifierWToBRoleClaim{ClaimedAt: record.ClaimedAt, HolderEpoch: identifierRoleClaimHolderEpoch(record.GrantID, record.BoundEpoch, record.BoundGrantID)}, nil
}

func identifierRoleClaimHolderEpoch(grantID string, bound uint64, boundGrantID string) uint64 {
	prefix, random, found := strings.Cut(grantID, "-")
	hex := found && len(random) == 32 && strings.Trim(random, "0123456789abcdef") == ""
	if epoch, err := strconv.ParseUint(prefix, 10, 64); hex && err == nil && epoch > 0 && prefix[0] != '0' && strings.Trim(prefix, "0123456789") == "" {
		return epoch
	}
	if boundGrantID == grantID {
		return bound
	}
	return 0
}

func wtobWB73Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	claim, named := c.Fixture.RoleClaims[c.Answer]
	if !named {
		return nil
	}
	want := map[string]uint64{"holder_epoch": claim.HolderEpoch}
	switch c.B.Status {
	case http.StatusNotFound:
		if claim.ClaimedAt < 0 {
			return fmt.Errorf("WB-73: B's record of the role holds claimed_at %d, before 1970", claim.ClaimedAt)
		}
		want["claimed_at"] = uint64(claim.ClaimedAt)
	case http.StatusOK:
	default:
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-73", "$", func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return nil, nil, false, errors.New("WB-73 requires both role answers to be objects")
		}
		if c.B.Status == http.StatusNotFound && wtobFxText(r["holder"]) == "" {
			return nil, nil, false, errors.New("B's 404 names no holder, where only a lapsed holder's 404 carries the claim's members")
		}
		o := maps.Clone(r)
		for _, member := range slices.Sorted(maps.Keys(want)) {
			if _, wHas := l[member]; wHas {
				return nil, nil, false, fmt.Errorf("W's answer carries %s, which W never answers", member)
			}
			v, bHas := r[member]
			switch {
			case want[member] == 0 && bHas:
				return nil, nil, false, fmt.Errorf("B's answer carries %s %s, where B's record of the role holds none", member, wtobFxShownJSON(v))
			case want[member] != 0 && !bHas:
				return nil, nil, false, fmt.Errorf("B's answer lacks %s, where B's record of the role holds %d", member, want[member])
			case bHas && wtobFxText(v) != strconv.FormatUint(want[member], 10):
				return nil, nil, false, fmt.Errorf("B's %s is %s, not its record's %d", member, wtobFxShownJSON(v), want[member])
			}
			delete(o, member)
		}
		return left, o, false, nil
	}))
	return nil
}

func wtobWB73Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobWB74Gauges = map[string][]string{
	"envoy_dispatch_ci_intake_held_messages":          {"0"},
	"envoy_dispatch_ci_intake_lag_messages":           {"0"},
	"envoy_dispatch_ci_intake_oldest_pending_seconds": {"0"},
	"envoy_dispatch_ci_intake_bound":                  {"0", "1"},
}

var wtobWB74Families = func() []wtobFxMetricFamily {
	var out []wtobFxMetricFamily
	for _, name := range slices.Sorted(maps.Keys(wtobWB74Gauges)) {
		out = append(out, wtobFxMetricFamily{name: name, labels: map[string]func(string) bool{}})
	}
	return out
}()

func wtobWB74Judge(samples map[string]wtobFxMetricSample) error {
	if err := wtobFxMetricShape(wtobWB74Families)(samples); err != nil {
		return err
	}
	values := map[string]string{}
	for series, sample := range samples {
		values[sample.name] = sample.value
		value, err := strconv.ParseFloat(sample.value, 64)
		if err != nil || !slices.ContainsFunc(wtobWB74Gauges[sample.name], func(want string) bool { w, _ := strconv.ParseFloat(want, 64); return value == w }) {
			return fmt.Errorf("B's %s is %s, where a quiet CI intake gives it %v", series, sample.value, wtobWB74Gauges[sample.name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wtobWB74Gauges)) {
		if _, ok := values[name]; !ok {
			return fmt.Errorf("B's scrape lacks %s, which every scrape of a process with NATS carries", name)
		}
	}
	return nil
}

func wtobWB74Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB74Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if b := c.B.Logs[wtobFxMetricsStream]; len(b) == 1 {
		for _, series := range slices.Sorted(maps.Keys(b[0].Attrs)) {
			name := wtobFxMetricSampleOf(series, b[0].Attrs[series]).name
			if _, gauge := wtobWB74Gauges[name]; strings.HasPrefix(name, "envoy_dispatch_ci_") && !gauge {
				return fmt.Errorf("log:%s: B's scrape holds %s, a CI intake series no quiet intake serves", wtobFxMetricsStream, series)
			}
		}
	}
	return wtobFxMetricTakeOut(c, out, "WB-74", "the CI intake's gauges", wtobWB74Families, wtobWB74Judge)
}

var wtobWB75Members = []string{"queued_ms", "elapsed_ms"}

const wtobWB75Timeout = 120 * time.Second

func wtobWB75Calls(l, r any, span time.Duration) (any, error) {
	switch rv := r.(type) {
	case map[string]any:
		lv, _ := l.(map[string]any)
		if lv == nil {
			return r, nil
		}
		o := maps.Clone(rv)
		for _, k := range slices.Sorted(maps.Keys(rv)) {
			le, ok := lv[k]
			if !ok {
				continue
			}
			if k == "calls" {
				calls, err := wtobWB75Strip(le, rv[k], span)
				if err != nil {
					return nil, err
				}
				o[k] = calls
				continue
			}
			e, err := wtobWB75Calls(le, rv[k], span)
			if err != nil {
				return nil, err
			}
			o[k] = e
		}
		return o, nil
	case []any:
		la, _ := l.([]any)
		if len(la) != len(rv) {
			return r, nil
		}
		o := make([]any, len(rv))
		for i := range rv {
			e, err := wtobWB75Calls(la[i], rv[i], span)
			if err != nil {
				return nil, err
			}
			o[i] = e
		}
		return o, nil
	}
	return r, nil
}

func wtobWB75Strip(l, r any, span time.Duration) (any, error) {
	lCalls, _ := l.([]any)
	rCalls, _ := r.([]any)
	if len(lCalls) != len(rCalls) {
		return r, nil
	}
	out := make([]any, len(rCalls))
	for i := range rCalls {
		lCall, _ := lCalls[i].(map[string]any)
		rCall, _ := rCalls[i].(map[string]any)
		if lCall == nil || rCall == nil {
			out[i] = rCalls[i]
			continue
		}
		for _, member := range wtobWB75Members {
			if _, wHas := lCall[member]; wHas {
				return nil, fmt.Errorf("W's model call holds %s, a member W's call record lacks", member)
			}
			v, bHas := rCall[member]
			if !bHas {
				return nil, fmt.Errorf("B's model call lacks %s, which every call B records carries", member)
			}
			ms, ok := wtobFxInt(v)
			if !ok || ms < 0 {
				return nil, fmt.Errorf("B's model call %s is %s, no whole number of milliseconds of 0 or more", member, wtobFxShownJSON(v))
			}
			if time.Duration(ms)*time.Millisecond > span {
				return nil, fmt.Errorf("B's model call %s %d ms is longer than %s, the span of the request that made it", member, ms, span)
			}
		}
		out[i] = wtobWithout(rCall, wtobWB75Members...)
	}
	return out, nil
}

func wtobWB75Span(c *identifierWToBCase) time.Duration {
	switch {
	case c.Fixture.DefinitionSeed != nil:
		return c.Fixture.DefinitionSeed.Span.End.Sub(c.Fixture.DefinitionSeed.Span.Start)
	case strings.EqualFold(c.Request.Method, http.MethodPost) && slices.Contains(wtobWB75Writes, strings.Replace(c.Request.Pattern, "/api/v2/", "/api/v1/", 1)):
		return c.B.Window.End.Sub(c.B.Window.Start)
	}
	return wtobWB75Timeout
}

var wtobWB75Writes = []string{"/api/v1/definitions", "/api/v1/asks/{id}/rewrites"}

func wtobWB75Timed(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		if calls, ok := v["calls"].([]any); ok && slices.ContainsFunc(calls, func(call any) bool {
			m, _ := call.(map[string]any)
			return slices.ContainsFunc(wtobWB75Members, func(member string) bool { _, has := m[member]; return has })
		}) {
			return true
		}
		return slices.ContainsFunc(slices.Collect(maps.Values(v)), wtobWB75Timed)
	case []any:
		return slices.ContainsFunc(v, wtobWB75Timed)
	}
	return false
}

func wtobWB75Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	span := wtobWB75Span(c)
	rule := func(left, right any) (any, any, bool, error) {
		o, err := wtobWB75Calls(left, right, span)
		if err != nil {
			return nil, nil, false, err
		}
		if texts := c.Fixture.ModelTexts; texts != nil {
			l, r, err := wtobWB75Tokens(left, o, *texts)
			if err != nil {
				return nil, nil, false, err
			}
			return l, r, false, nil
		}
		return left, o, false, nil
	}
	if wtobFxSucceeded(c.B) && len(c.B.Body) > 0 && wtobWB75Timed(identifierDecodedBody(c.B)) {
		out.Paths = append(out.Paths, wtobFxPath("WB-75", "$", rule))
	}
	if _, b, ok := wtobFxObserved(c); ok {
		for _, table := range []string{"definitions", "ask_rewrites"} {
			if slices.ContainsFunc(b.Tables[table], func(row r4TableRow) bool { return wtobWB75Timed(row.Columns) }) {
				out.Paths = append(out.Paths, wtobFxPath("WB-75", "table:"+table+"[*]", rule))
			}
		}
	}
	return nil
}

func wtobWB75Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

func wtobWB75Tokens(l, r any, texts [2][]string) (any, any, error) {
	lm, lok := l.(map[string]any)
	rm, rok := r.(map[string]any)
	if lok && rok {
		lo, ro := maps.Clone(lm), maps.Clone(rm)
		for _, k := range slices.Sorted(maps.Keys(rm)) {
			le, held := lm[k]
			if !held {
				continue
			}
			var err error
			if k == "calls" {
				lo[k], ro[k], err = wtobWB75CallTokens(le, rm[k], texts)
			} else {
				lo[k], ro[k], err = wtobWB75Tokens(le, rm[k], texts)
			}
			if err != nil {
				return nil, nil, err
			}
		}
		return lo, ro, nil
	}
	la, laok := l.([]any)
	ra, raok := r.([]any)
	if !laok || !raok || len(la) != len(ra) {
		return l, r, nil
	}
	lo, ro := make([]any, len(la)), make([]any, len(ra))
	for i := range la {
		var err error
		if lo[i], ro[i], err = wtobWB75Tokens(la[i], ra[i], texts); err != nil {
			return nil, nil, err
		}
	}
	return lo, ro, nil
}

func wtobWB75CallTokens(l, r any, texts [2][]string) (any, any, error) {
	lCalls, _ := l.([]any)
	rCalls, _ := r.([]any)
	var out [2][]any
	for side, calls := range [2][]any{lCalls, rCalls} {
		name := [2]string{"W", "B"}[side]
		if len(calls) != len(texts[side]) {
			return nil, nil, fmt.Errorf("%s's %d model calls are not the %d requests its stand-in got", name, len(calls), len(texts[side]))
		}
		out[side] = make([]any, len(calls))
		for i, call := range calls {
			m, _ := call.(map[string]any)
			want := max(utf8.RuneCountInString(texts[side][i])/4, 1)
			if got, ok := wtobFxInt(m["input_tokens"]); !ok || got != int64(want) {
				return nil, nil, fmt.Errorf("%s's model call %d counts input_tokens %s, where its stand-in counts %d of the text it got", name, i, wtobFxShownJSON(m["input_tokens"]), want)
			}
			out[side][i] = wtobWithout(m, "input_tokens")
		}
	}
	return out[0], out[1], nil
}
