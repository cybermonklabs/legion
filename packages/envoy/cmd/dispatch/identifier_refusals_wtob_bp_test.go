package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	wtobFxPersonLogin   = "ada@example.test"
	wtobFxBrokerSession = "0195d1a0-3242-7000-8000-00000000e2e2"
)

func wtobFxRowPaths(out *identifierWToBRules, entry, table string, rows []r4TableRow, image func(left, right any) (any, any, bool, error)) {
	for _, name := range []string{"before", "after"} {
		if slices.ContainsFunc(rows, func(row r4TableRow) bool { return wtobFxImage(row, name) != nil }) {
			out.Paths = append(out.Paths, wtobFxPath(entry, "table:"+table+"[*]."+name, image))
		}
	}
	if slices.ContainsFunc(rows, func(row r4TableRow) bool { return wtobFxOperation(row) == "" }) {
		out.Paths = append(out.Paths, wtobFxPath(entry, "table:"+table+"[*]", image))
	}
}

const wtobWB54Header = "Dispatch-Token-Expires"

func wtobFxPresentedToken(c *identifierWToBCase) (identifierWindowToken, bool) {
	name, readOnly := "", false
	switch c.Request.Credential {
	case credPersonalPerson:
		name = "idref-person"
	case credPersonalSettings:
		name = "idref-settings"
	case credPersonalRead:
		name, readOnly = "idref-read", true
	default:
		return identifierWindowToken{}, false
	}
	if c.B.RequestEffects == nil {
		return identifierWindowToken{}, false
	}
	tokens := c.B.RequestEffects.Tokens
	i := slices.IndexFunc(tokens, func(t identifierWindowToken) bool {
		return t.Owner == wtobFxPersonLogin && t.Name == name && t.ReadOnly == readOnly
	})
	if i < 0 {
		return identifierWindowToken{}, false
	}
	return tokens[i], true
}

func wtobWB54Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	_, named := c.B.Header[wtobWB54Header]
	key, _, b, keyed := wtobKeyRows(c)
	bHeaders, _ := b["headers"].(map[string]any)
	_, stored := bHeaders[wtobWB54Header]
	stored = stored && keyed && c.Shape != wtobShapeRefusedWrite
	if !named && !stored {
		return nil
	}
	token := c.Request.Token
	if token.Unread != "" {
		return fmt.Errorf("WB-54: B names a token expiry, and B's row of the token the request presented was not read: %s", token.Unread)
	}
	if token.Expires == "" {
		return nil
	}
	if named {
		want, err := time.Parse(time.RFC3339Nano, token.Expires)
		if err != nil {
			return fmt.Errorf("WB-54: B's row of the request's token expires %q, which is no RFC 3339 time", token.Expires)
		}
		out.Answer = append(out.Answer, wtobWB54Rule(want, token.Expires))
	}
	if stored {
		out.Paths = append(out.Paths, wtobWB54StoredRule(wtobKeyPath(key, "headers"), token.Expires))
	}
	return nil
}

func wtobWB54StoredRule(at, expires string) identifierWToBPathRule {
	rule := wtobRule("WB-54")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		newLeft, newRight, err := wtobStoredHeaders("WB-54", left, right, map[string][]string{wtobWB54Header: {expires}}, res, at)
		return newLeft, newRight, false, err
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

func wtobWB54StoredLine(value any, token identifierSentToken) error {
	if token.Unread != "" {
		return fmt.Errorf("WB-54: a kept row stores a token expiry, and B's row of the token the request presented was not read: %s", token.Unread)
	}
	if lines, _ := wtobFxStrings(value); token.Expires == "" || !slices.Equal(lines, []string{token.Expires}) {
		return fmt.Errorf("WB-54: the kept row stores %s %q, where the token the request presented expires %q", wtobWB54Header, lines, token.Expires)
	}
	return nil
}

func wtobWB54Rule(want time.Time, wantText string) identifierCompatibilityRule {
	rule := wtobRule("WB-54")
	rule.HeaderChecks[wtobWB54Header] = func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		fail := func(why string) bool {
			res.Differences = append(res.Differences, fmt.Sprintf("compat rule WB-54 header:%s %s: left=%q(%t) right=%q(%t)", wtobWB54Header, why, lVals, lPresent, rVals, rPresent))
			return true
		}
		switch {
		case lPresent:
			return fail("is on W, which names no token's expiry")
		case !rPresent || len(rVals) != 1:
			return fail("must be one line on B")
		}
		if at, err := time.Parse(time.RFC3339Nano, rVals[0]); err != nil || !at.Equal(want) {
			return fail("must be " + wantText + ", the expires_at of B's row of the request's token")
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:" + wtobWB54Header, Kind: "compat", Source: "WB-54"})
		return true
	}
	return rule
}

func wtobWB54Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobR4KeyRows(c, func(table string, _, bRow r4TableRow) error {
		headers, _ := bRow.Columns["headers"].(map[string]any)
		if _, stored := headers[wtobWB54Header]; !stored {
			return nil
		}
		key := wtobR4RowIdempotencyKey(bRow)
		var tokens []identifierSentToken
		for _, name := range slices.Sorted(maps.Keys(c.B.Answers)) {
			if sent := c.B.Answers[name].Sent; sent != nil && key != "" && sent.IdempotencyKey == key && !slices.Contains(tokens, sent.Token) {
				tokens = append(tokens, sent.Token)
			}
		}
		switch {
		case len(tokens) != 1:
			return fmt.Errorf("WB-54: B's R4 row %s of %s keeps a token expiry, and B's answers presented %d tokens under its key, where one must be", bRow.Key, table, len(tokens))
		case tokens[0].Unread != "":
			return fmt.Errorf("WB-54: B's row of the token presented under R4 row %s's key was not read: %s", bRow.Key, tokens[0].Unread)
		case tokens[0].Expires == "":
			return nil
		}
		out.Paths = append(out.Paths, wtobWB54StoredRule(r4TableLocation(table, bRow.Key, "headers").canonicalPath(), tokens[0].Expires))
		return nil
	})
}

const wtobWB55Days = 90

var wtobWB55Prefixes = []string{"/api/v1/me/agent-tokens", "/api/v2/me/agent-tokens"}

func wtobWB55Route(pattern string) bool {
	return slices.ContainsFunc(wtobWB55Prefixes, func(prefix string) bool { return pattern == prefix || strings.HasPrefix(pattern, prefix+"/") })
}

func wtobWB55Named(c *identifierWToBCase) *time.Time {
	if !strings.EqualFold(c.Request.Method, http.MethodPost) || !slices.Contains(wtobWB55Prefixes, c.Request.Pattern) {
		return nil
	}
	var body struct {
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if json.Unmarshal(c.Request.Body, &body) != nil {
		return nil
	}
	return body.ExpiresAt
}

func wtobWB55Expiry(object map[string]any, named *time.Time) error {
	text := wtobFxText(object["expires_at"])
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return fmt.Errorf("expires_at %s is no RFC 3339 time", wtobFxShownJSON(object["expires_at"]))
	}
	if named != nil {
		if want := named.Round(time.Microsecond); !at.Equal(want) {
			return fmt.Errorf("expires_at %s is not %s, the expiry the mint's body named", text, want.UTC().Format(time.RFC3339Nano))
		}
		return nil
	}
	created, err := time.Parse(time.RFC3339Nano, wtobFxText(object["created_at"]))
	if err != nil {
		return fmt.Errorf("created_at %s is no RFC 3339 time, so expires_at is after no mint", wtobFxShownJSON(object["created_at"]))
	}
	if want := created.UTC().AddDate(0, 0, wtobWB55Days); !at.Equal(want) {
		return fmt.Errorf("expires_at %s is not %s, %d days after created_at", text, want.Format(time.RFC3339Nano), wtobWB55Days)
	}
	return nil
}

func wtobWB55Body(named *time.Time) func(left, right any) (any, any, bool, error) {
	var strip func(l, r any, root bool) (any, error)
	strip = func(l, r any, root bool) (any, error) {
		switch rv := r.(type) {
		case map[string]any:
			lv, _ := l.(map[string]any)
			if lv == nil {
				return r, nil
			}
			o := maps.Clone(rv)
			if _, bHas := rv["expires_at"]; bHas && rv["prefix"] != nil {
				if _, wHas := lv["expires_at"]; wHas {
					return nil, errors.New("W's token carries expires_at, which W's answers never carry")
				}
				var given *time.Time
				if root {
					given = named
				}
				if err := wtobWB55Expiry(rv, given); err != nil {
					return nil, fmt.Errorf("B's token: %w", err)
				}
				delete(o, "expires_at")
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

func wtobWB55Image(table string, named *time.Time, migrated identifierTimeWindow) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		if _, bHas := r["expires_at"]; !bHas {
			return left, right, false, nil
		}
		if _, wHas := l["expires_at"]; wHas {
			return nil, nil, false, fmt.Errorf("W's %s row holds expires_at, a column W's schema lacks", table)
		}
		err := wtobWB55Expiry(r, nil)
		if err != nil && named != nil && wtobWB55Expiry(r, named) == nil {
			err = nil
		}
		if err != nil {
			if migratedErr := wtobWB55Migrated(r, migrated); migratedErr == nil {
				err = nil
			} else {
				err = fmt.Errorf("%w; nor %w", err, migratedErr)
			}
		}
		if err != nil {
			return nil, nil, false, fmt.Errorf("B's %s row: %w", table, err)
		}
		o := maps.Clone(r)
		delete(o, "expires_at")
		return left, o, false, nil
	}
}

func wtobWB55ComparedRows(w, b []r4TableRow) []r4TableRow {
	token := func(row r4TableRow) [2]string {
		image := wtobFxImage(row, "before")
		return [2]string{wtobFxText(image["owner"]), wtobFxText(image["name"])}
	}
	changed := map[[2]string]bool{}
	for _, row := range w {
		if wtobFxOperation(row) == "changed" {
			changed[token(row)] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(b), func(row r4TableRow) bool {
		return identifierTokenUseOnly(row) && !changed[token(row)]
	})
}

func wtobWB55Migrated(object map[string]any, migrated identifierTimeWindow) error {
	if migrated.Start.IsZero() || migrated.End.IsZero() {
		return errors.New("no process is recorded migrating the database")
	}
	at, err := time.Parse(time.RFC3339Nano, wtobFxText(object["expires_at"]))
	if err != nil {
		return fmt.Errorf("expires_at %s is no RFC 3339 time", wtobFxShownJSON(object["expires_at"]))
	}
	created, err := time.Parse(time.RFC3339Nano, wtobFxText(object["created_at"]))
	if err != nil {
		return fmt.Errorf("created_at %s is no RFC 3339 time", wtobFxShownJSON(object["created_at"]))
	}
	ran := at.UTC().AddDate(0, 0, -wtobWB55Days)
	switch {
	case !migrated.contains(ran):
		return fmt.Errorf("expires_at %s is not %d days after an instant of the migration, from %s to %s",
			wtobFxText(object["expires_at"]), wtobWB55Days, migrated.Start.UTC().Format(time.RFC3339Nano), migrated.End.UTC().Format(time.RFC3339Nano))
	case ran.Before(created):
		return fmt.Errorf("expires_at %s is %d days after %s, before the row's created_at %s", wtobFxText(object["expires_at"]), wtobWB55Days,
			ran.Format(time.RFC3339Nano), wtobFxText(object["created_at"]))
	}
	return nil
}

func wtobWB55Stored(named *time.Time) func(left, right any) (any, any, bool, error) {
	body := wtobWB55Body(named)
	return func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		raw, isRaw := identifierEffectBytes(r["raw"])
		token, _ := r["json"].(map[string]any)
		wToken, _ := l["json"].(map[string]any)
		if !isRaw || token == nil || wToken == nil {
			return left, right, false, nil
		}
		if _, held := token["expires_at"]; !held {
			return left, right, false, nil
		}
		_, stripped, _, err := body(l["json"], token)
		if err != nil {
			return nil, nil, false, fmt.Errorf("B's stored answer: %w", err)
		}
		if raw, _, err = identifierCutMember(slices.Clone(raw), "$.expires_at"); err != nil {
			return nil, nil, false, fmt.Errorf("B's stored answer: %w", err)
		}
		o := maps.Clone(r)
		o["json"], o["raw"] = stripped, identifierRawJSONBytes(raw)
		return left, o, false, nil
	}
}

func wtobWB55Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	named := wtobWB55Named(c)
	answer := c.B
	if strings.EqualFold(c.Request.Method, http.MethodHead) && answer.PairedGET != nil {
		answer = *answer.PairedGET
	}
	if wtobWB55Route(c.Request.Pattern) && wtobFxSucceeded(answer) && len(answer.Body) > 0 {
		out.Paths = append(out.Paths, wtobFxPath("WB-55", "$", wtobWB55Body(named)))
		if key, w, b, ok := wtobKeyRows(c); ok && w["response"] != nil && b["response"] != nil {
			out.Paths = append(out.Paths, wtobFxPath("WB-55", wtobKeyPath(key, "response"), wtobWB55Stored(named)))
		}
	}
	if w, b, ok := wtobFxObserved(c); ok {
		for _, table := range identifierTokenTables {
			wtobFxRowPaths(out, "WB-55", table, wtobWB55ComparedRows(w.Tables[table], b.Tables[table]), wtobWB55Image(table, named, b.MigratedAt))
		}
	}
	return nil
}

func wtobWB55Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, table := range identifierTokenTables {
		wtobFxRowPaths(out, "WB-55", table, c.B.Tables[table], wtobWB55Image(table, nil, identifierTimeWindow{}))
	}
	return nil
}

var wtobWB56Families = []wtobFxMetricFamily{
	{name: "envoy_dispatch_auth_duration_seconds", histogram: true, labels: map[string]func(string) bool{
		"credential": wtobFxOneOf("cookie", "iap", "header", "personal_token", "broker_token", "shared_token", "service_token", "none"),
	}},
}

var wtobWB56Bounds = slices.Sorted(slices.Values([]string{"0.0025", "0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1", "+Inf"}))

func wtobWB56Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB56Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	shape := wtobFxMetricShape(wtobWB56Families)
	return wtobFxMetricTakeOut(c, out, "WB-56", "the series of B's time on authentication", wtobWB56Families, func(samples map[string]wtobFxMetricSample) error {
		if err := shape(samples); err != nil {
			return err
		}
		bounds := map[string][]string{}
		for _, series := range slices.Sorted(maps.Keys(samples)) {
			if s := samples[series]; s.name == wtobWB56Families[0].name+"_bucket" {
				bounds[s.labels["credential"]] = append(bounds[s.labels["credential"]], s.labels["le"])
			}
		}
		for _, credential := range slices.Sorted(maps.Keys(bounds)) {
			if got := slices.Sorted(slices.Values(bounds[credential])); !slices.Equal(got, wtobWB56Bounds) {
				return fmt.Errorf("B's %s{credential=%q} has the buckets %v, where the entry permits exactly %v", wtobWB56Families[0].name, credential, got, wtobWB56Bounds)
			}
		}
		return nil
	})
}

var wtobWB57Columns = []string{"first_at", "login", "session_id"}

func wtobWB57Rows(wTables, bTables map[string][]r4TableRow, window identifierTimeWindow, proved map[string]string) ([]string, error) {
	if rows := wTables["session_owners"]; len(rows) > 0 {
		return nil, fmt.Errorf("W's window changed session_owners row %s, which nothing at W writes", rows[0].Key)
	}
	pairs := map[string]bool{}
	var keys []string
	for _, row := range bTables["session_owners"] {
		image := wtobFxImage(row, "after")
		session := wtobFxText(image["session_id"])
		login, tied := proved[session]
		first, err := time.Parse(time.RFC3339Nano, wtobFxText(image["first_at"]))
		switch {
		case wtobFxOperation(row) != "added" || image == nil:
			return nil, fmt.Errorf("a session_owners row was %s, where B' only inserts a tie", wtobFxOperation(row))
		case !slices.Equal(slices.Sorted(maps.Keys(image)), wtobWB57Columns):
			return nil, fmt.Errorf("a session_owners row holds the columns %v, not the table's %v", slices.Sorted(maps.Keys(image)), wtobWB57Columns)
		case !tied:
			return nil, fmt.Errorf("a session_owners row names session %q, which no broker token of the window's requests proved", session)
		case wtobFxText(image["login"]) != login:
			return nil, fmt.Errorf("a session_owners row names %q, not the broker token's person %s", wtobFxText(image["login"]), login)
		case pairs[session]:
			return nil, fmt.Errorf("a second session_owners row of the pair (%s, %s)", session, login)
		case err != nil || !window.contains(first):
			return nil, fmt.Errorf("a session_owners row's first_at %s is outside B's window", wtobFxShownJSON(image["first_at"]))
		}
		pairs[session] = true
		keys = append(keys, row.Key)
	}
	return keys, nil
}

func wtobWB57Prove(proved map[string]string, request identifierWToBRequest) {
	if tie := request.BrokerTie; tie.Session != "" && tie.Login != "" {
		proved[tie.Session] = tie.Login
	}
}

func wtobWB57Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok || len(b.Tables["session_owners"]) == 0 {
		return nil
	}
	proved := map[string]string{}
	wtobWB57Prove(proved, c.Request)
	keys, err := wtobWB57Rows(w.Tables, b.Tables, b.Window, proved)
	if err != nil {
		return fmt.Errorf("WB-57: %w", err)
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-57", Source: "the tie of the broker token's session to its person", Side: 1, Table: "session_owners", Rows: keys})
	return nil
}

func wtobWB57Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if len(c.B.Tables["session_owners"]) == 0 {
		return nil
	}
	proved := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(c.Requests)) {
		wtobWB57Prove(proved, identifierWToBFillRequest(c.Requests[name], c.B.Answers[name].Sent))
	}
	for _, name := range slices.Sorted(maps.Keys(c.B.Answers)) {
		wtobWB57Prove(proved, identifierWToBFillRequest(c.Requests[name], c.B.Answers[name].Sent))
	}
	keys, err := wtobWB57Rows(c.W.Tables, c.B.Tables, c.B.Window, proved)
	if err != nil {
		return fmt.Errorf("WB-57: %w", err)
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-57", Source: "the tie of a broker token's session to its person", Side: 1, Table: "session_owners", Rows: keys})
	return nil
}

const (
	wtobWB58Source   = "dispatch architecture: scheduled source"
	wtobWB58Finished = "dispatch architecture: scheduled pass finished"
)

var (
	wtobWB58SourceAttrs   = []string{"due", "github_requests", "level", "msg", "pass_at", "project", "repo", "time"}
	wtobWB58FinishedAttrs = []string{"level", "msg", "pass_at", "sources", "time"}
)

func wtobWB58Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB58Scheduled(e r4LogEntry) bool {
	return e.Attrs["msg"] == wtobWB58Source || e.Attrs["msg"] == wtobWB58Finished
}

func wtobWB58Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	scheduled := wtobWB58Scheduled
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		if !slices.ContainsFunc(c.B.Logs[stream], scheduled) {
			continue
		}
		if slices.ContainsFunc(c.W.Logs[stream], scheduled) {
			return fmt.Errorf("WB-58: log:%s: W's stream holds a scheduled architecture pass's line, which W never logs", stream)
		}
		var lines []int
		sources, finished := map[string]int64{}, map[string][]int64{}
		for j, e := range c.B.Logs[stream] {
			if !scheduled(e) {
				continue
			}
			lines = append(lines, j)
			fail := func(why string, args ...any) error {
				return fmt.Errorf("WB-58: log:%s line %d: %s", stream, j, fmt.Sprintf(why, args...))
			}
			msg, passText := wtobFxText(e.Attrs["msg"]), wtobFxText(e.Attrs["pass_at"])
			want := wtobWB58SourceAttrs
			if msg == wtobWB58Finished {
				want = wtobWB58FinishedAttrs
			}
			passAt, passErr := time.Parse(time.RFC3339Nano, passText)
			logged, loggedErr := time.Parse(time.RFC3339Nano, wtobFxText(e.Attrs["time"]))
			switch {
			case !slices.Equal(slices.Sorted(maps.Keys(e.Attrs)), want):
				return fail("%q holds the attributes %v, where it carries exactly %v", msg, slices.Sorted(maps.Keys(e.Attrs)), want)
			case e.Attrs["level"] != "INFO":
				return fail("%q is at level %v, where the pass logs it at INFO", msg, e.Attrs["level"])
			case passErr != nil || loggedErr != nil:
				return fail("pass_at %q or time %v is no RFC 3339 time", passText, e.Attrs["time"])
			case passAt.After(logged):
				return fail("pass_at %s is after the line's own time %s", passText, logged.Format(time.RFC3339Nano))
			case e.Window.Start.IsZero():
				return fail("%q carries no life of the process that logged it, which bounds its pass_at %s", msg, passText)
			case passAt.Before(e.Window.Start):
				return fail("pass_at %s is before its process's first line, at %s", passText, e.Window.Start.Format(time.RFC3339Nano))
			case passAt.After(e.Window.End):
				return fail("pass_at %s is after its process's output was read, at %s", passText, e.Window.End.Format(time.RFC3339Nano))
			}
			if msg == wtobWB58Source {
				if _, isBool := e.Attrs["due"].(bool); !isBool {
					return fail("due is %s, no boolean", wtobFxShownJSON(e.Attrs["due"]))
				}
				if n, ok := wtobFxInt(e.Attrs["github_requests"]); !ok || n < 0 {
					return fail("github_requests is %s, no non-negative integer", wtobFxShownJSON(e.Attrs["github_requests"]))
				}
				sources[passText]++
				continue
			}
			n, ok := wtobFxInt(e.Attrs["sources"])
			if !ok || n < 0 {
				return fail("sources is %s, no non-negative integer", wtobFxShownJSON(e.Attrs["sources"]))
			}
			finished[passText] = append(finished[passText], n)
		}
		passes := slices.Sorted(maps.Keys(finished))
		for _, passText := range slices.Sorted(maps.Keys(sources)) {
			if _, ended := finished[passText]; !ended {
				passes = append(passes, passText)
			}
		}
		for _, passText := range passes {
			switch counts := finished[passText]; {
			case len(counts) != 1:
				return fmt.Errorf("WB-58: log:%s holds %d finished lines of the pass at %s, where a pass logs one", stream, len(counts), passText)
			case counts[0] != sources[passText]:
				return fmt.Errorf("WB-58: log:%s: the pass at %s finished naming %d sources, where the stream holds %d of its source lines", stream, passText, counts[0], sources[passText])
			}
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-58", Source: "the scheduled architecture pass's lines", Side: 1, Stream: stream, Lines: lines})
	}
	return nil
}

var wtobWB59Types = func() map[identifierWToBRouteKey]string {
	out := map[identifierWToBRouteKey]string{}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, suffix := range []string{"", "/rating", "/experiment", "/commit-set"} {
			out[identifierWToBRouteKey{http.MethodPut, version + "/issues/{key}/steps/{id}" + suffix}] = model.StepRecordedEventType
		}
		out[identifierWToBRouteKey{http.MethodPut, version + "/issues/{key}/plans/{id}"}] = model.PlanRecordedEventType
	}
	return out
}()

var wtobWB59Owners = []string{"issue_key", "artifact_id", "project_key"}

func wtobWB59Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	typ := wtobWB59Types[identifierWToBRouteKey{strings.ToUpper(c.Request.Method), c.Request.Pattern}]
	w, b, ok := wtobFxObserved(c)
	if typ == "" || !ok || !wtobFxSucceeded(c.B) {
		return nil
	}
	records := func(d *identifierRequestEffectDelta) []r4TableRow {
		return slices.DeleteFunc(wtobFxAdded(d, "events"), func(row r4TableRow) bool { return wtobFxImage(row, "after")["type"] != typ })
	}
	rows := records(b)
	switch {
	case len(rows) == 0:
		return nil
	case len(records(w)) > 0:
		return fmt.Errorf("WB-59: W's window appended a %s event, which W never appends", typ)
	case len(rows) > 1:
		return fmt.Errorf("WB-59: B's window appended %d %s events, where a write appends one", len(rows), typ)
	}
	row := rows[0]
	event := wtobFxImage(row, "after")
	id := wtobFxEventID(event)
	for _, column := range wtobWB59Owners {
		if event[column] != nil {
			return fmt.Errorf("WB-59: B's %s event %s names %s %s, where a record event has no owner", typ, id, column, wtobFxShownJSON(event[column]))
		}
	}
	if seq, ok := wtobFxInt(event["seq"]); !ok || seq != 0 {
		return fmt.Errorf("WB-59: B's %s event %s holds seq %s, where a record event draws none", typ, id, wtobFxShownJSON(event["seq"]))
	}
	if event["notify"] != false {
		return fmt.Errorf("WB-59: B's %s event %s holds notify %s, where both record types are quiet", typ, id, wtobFxShownJSON(event["notify"]))
	}
	if err := wtobWB59Payload(c, event); err != nil {
		return fmt.Errorf("WB-59: B's %s event %s: %w", typ, id, err)
	}
	if err := wtobWB59Written(c, b, row, event); err != nil {
		return fmt.Errorf("WB-59: B's %s event %s: %w", typ, id, err)
	}
	key, _ := wtobFxParam(c.Request, "key")
	project := wtobProjectOf(key)
	subject := contracts.DispatchRecordSubject(project, key, typ)
	var copies []int
	for i, call := range b.Calls["nats"] {
		if wtobFxCallEvent(call) != id {
			continue
		}
		if call["subject"] != subject {
			return fmt.Errorf("WB-59: B published its %s event %s on %v, where its record subject is %s", typ, id, call["subject"], subject)
		}
		if err := wtobWB59Envelope(call, id, typ, key, project); err != nil {
			return fmt.Errorf("WB-59: B's publish of its %s event %s: %w", typ, id, err)
		}
		copies = append(copies, i)
	}
	if len(copies) != 1 {
		return fmt.Errorf("WB-59: B published %d copies of its %s event %s, where the outbox publishes one on %s", len(copies), typ, id, subject)
	}
	bHead, bCounted := b.Probes["nats_stream_head"]
	if wHead, wCounted := w.Probes["nats_stream_head"]; bCounted && wCounted && bHead-wHead != 1 {
		return fmt.Errorf("WB-59: B's stream head moved %d past W's, where its %s event's one message is the difference", bHead-wHead, typ)
	}
	out.TakeOuts = append(out.TakeOuts,
		identifierWToBTakeOut{Entry: "WB-59", Source: "the write's " + typ + " event", Side: 1, Table: "events", Rows: []string{row.Key}},
		wtobFxTakeCalls("WB-59", "the publish of the write's "+typ+" event", 1, "nats", copies, b, "nats_stream_head"))
	return nil
}

func wtobWB59Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

func wtobWB59Envelope(call map[string]any, id, typ, key, project string) error {
	text, _ := identifierPublishEnvelope(call)["payload"].(string)
	decoded, err := decodeStrictJSON([]byte(text))
	carried, _ := decoded.(map[string]any)
	switch {
	case err != nil || carried == nil:
		return errors.New("its envelope carries no event")
	case wtobFxText(carried["id"]) != id || carried["type"] != typ:
		return fmt.Errorf("its envelope carries event %v of type %v", carried["id"], carried["type"])
	case carried["issue_key"] != key || carried["project"] != project:
		return fmt.Errorf("its envelope's event names issue %v of project %v, not the record's %s of %s", carried["issue_key"], carried["project"], key, project)
	case carried["quiet"] != true:
		return fmt.Errorf("its envelope's event holds quiet %v, where both record types are quiet", carried["quiet"])
	}
	return nil
}

func wtobWB59Payload(c *identifierWToBCase, event map[string]any) error {
	record, ok := identifierDecodedBody(c.B).(map[string]any)
	if !ok {
		return errors.New("B's answer is no record to hold the payload to")
	}
	record = maps.Clone(record)
	delete(record, "write_recipients")
	payload, _ := event["payload"].(map[string]any)
	payload = maps.Clone(payload)
	changed, ok := wtobFxStrings(payload["changed"])
	if !ok || len(changed) == 0 {
		return fmt.Errorf("its payload's changed is %s, where a write that sets a field names each", wtobFxShownJSON(payload["changed"]))
	}
	for _, member := range changed {
		if _, held := record[member]; !held {
			return fmt.Errorf("its payload's changed names %q, which is no member of B's record", member)
		}
	}
	delete(payload, "changed")
	if !jsonEqualExact(payload, record) {
		return fmt.Errorf("its payload %s is not B's answer record %s", wtobFxShownJSON(payload), wtobFxShownJSON(record))
	}
	return nil
}

func wtobWB59Written(c *identifierWToBCase, b *identifierRequestEffectDelta, row r4TableRow, event map[string]any) error {
	xmin := b.XMins["events"][row.Key]["after"]
	if xmin == "" {
		return errors.New("B's window holds no xmin of its row")
	}
	written := false
	for _, table := range []string{"workflow_nodes", "workflow_tuples"} {
		for _, workflow := range b.Tables[table] {
			written = written || b.XMins[table][workflow.Key]["after"] == xmin
		}
	}
	switch published := event["published_at"] != nil; {
	case !published && !written:
		return fmt.Errorf("its xmin %q is no transaction of the write's workflow rows, and the outbox has not recorded its publish", xmin)
	case published && written:
		return fmt.Errorf("its publish is recorded, and its xmin %q is still a workflow row's, which the outbox's record of the publish rewrites", xmin)
	case published:
		for _, table := range slices.Sorted(maps.Keys(b.XMins)) {
			for _, key := range slices.Sorted(maps.Keys(b.XMins[table])) {
				if b.XMins[table][key]["after"] != xmin {
					continue
				}
				i := slices.IndexFunc(b.Tables[table], func(r r4TableRow) bool { return r.Key == key })
				if table != "events" || i < 0 || wtobFxImage(b.Tables[table][i], "after")["published_at"] == nil {
					return fmt.Errorf("its xmin %q, the outbox's record of its publish, is also the transaction of %s row %s, where that record writes published events rows alone", xmin, table, key)
				}
			}
		}
	}
	id, _ := wtobFxParam(c.Request, "id")
	actor, _ := event["actor"].(map[string]any)
	for _, node := range b.Tables["workflow_nodes"] {
		image := wtobFxImage(node, "after")
		if image == nil || wtobFxText(image["id"]) != id {
			continue
		}
		maker, _ := image["made_by"].(map[string]any)
		if actor == nil || maker == nil || actor["kind"] != maker["kind"] || actor["id"] != maker["id"] {
			return fmt.Errorf("its actor %s is not the maker %s of the record's node", wtobFxShownJSON(event["actor"]), wtobFxShownJSON(image["made_by"]))
		}
	}
	return nil
}

var (
	wtobWB60Emits  = []any{model.StepRecordedEventType, model.PlanRecordedEventType}
	wtobWB60Fields = []any{"handoff.recorded:waits_for"}
)

var (
	wtobWB60WTupleKinds = []any{"anchored_to", "authored_by", "changed_by_run", "constrained_by", "decided_by", "followed_by", "from_ask",
		"has_kind", "in_document", "mentions", "needs", "owned_by", "parent", "part_of", "prevented_by", "serves", "shaped", "triggered_by"}
	wtobWB60BTupleKinds = []any{"anchored_to", "attests", "authored_by", "changed_by_run", "constrained_by", "decided_by", "followed_by",
		"from_ask", "has_kind", "in_document", "mentions", "needs", "owned_by", "parent", "part_of", "prevented_by", "serves", "shaped",
		"triggered_by"}
)

func wtobWB60Image(wOwn, bOwn string) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		r, err := wtobWB60Lists(l, r, bOwn)
		if err != nil {
			return nil, nil, false, err
		}
		if l, r, err = wtobWB60TupleKinds(l, r, wOwn, bOwn); err != nil {
			return nil, nil, false, err
		}
		return l, r, false, nil
	}
}

func wtobWB60Lists(l, r map[string]any, own string) (map[string]any, error) {
	_, emits := r["emits"]
	_, fields := r["emits_fields"]
	if !emits && !fields {
		if own != "" && wtobFxText(r["commit"]) == own {
			return nil, errors.New("B's own build's announcement row lacks emits and emits_fields, which B' writes in it")
		}
		return r, nil
	}
	for _, column := range []string{"emits", "emits_fields"} {
		if _, wHas := l[column]; wHas {
			return nil, fmt.Errorf("W's server_build_announcements row holds %s, a column W's schema lacks", column)
		}
	}
	commit := wtobFxText(r["commit"])
	switch {
	case !emits || !fields:
		return nil, errors.New("B's server_build_announcements row holds one of emits and emits_fields, where B's schema adds both")
	case own != "" && commit == own && (!jsonEqualExact(r["emits"], wtobWB60Emits) || !jsonEqualExact(r["emits_fields"], wtobWB60Fields)):
		return nil, fmt.Errorf("B's own build's announcement lists emits %s and emits_fields %s, where B' writes %s and %s",
			wtobFxShownJSON(r["emits"]), wtobFxShownJSON(r["emits_fields"]), wtobFxShownJSON(wtobWB60Emits), wtobFxShownJSON(wtobWB60Fields))
	case commit != own && (r["emits"] != nil || r["emits_fields"] != nil):
		return nil, fmt.Errorf("the announcement of build %s lists what it emits, where only B's own build writes the lists", commit)
	}
	o := maps.Clone(r)
	delete(o, "emits")
	delete(o, "emits_fields")
	return o, nil
}

func wtobWB60TupleKinds(l, r map[string]any, wOwn, bOwn string) (map[string]any, map[string]any, error) {
	if jsonEqualExact(l["tuple_kinds"], r["tuple_kinds"]) || wOwn == "" || bOwn == "" ||
		wtobFxText(l["commit"]) != wOwn || wtobFxText(r["commit"]) != bOwn {
		return l, r, nil
	}
	for _, side := range []struct {
		name      string
		got, want any
	}{{"W", l["tuple_kinds"], wtobWB60WTupleKinds}, {"B", r["tuple_kinds"], wtobWB60BTupleKinds}} {
		if !jsonEqualExact(side.got, side.want) {
			return nil, nil, fmt.Errorf("%s's own build's announcement lists tuple_kinds %s, where its build writes %s",
				side.name, wtobFxShownJSON(side.got), wtobFxShownJSON(side.want))
		}
	}
	l, r = maps.Clone(l), maps.Clone(r)
	delete(l, "tuple_kinds")
	delete(r, "tuple_kinds")
	return l, r, nil
}

func wtobWB60Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	wOwn, bOwn := cmp.Or(c.W.BuildCommit, w.BuildCommit), cmp.Or(c.B.BuildCommit, b.BuildCommit)
	wtobFxRowPaths(out, "WB-60", "server_build_announcements", b.Tables["server_build_announcements"], wtobWB60Image(wOwn, bOwn))
	return nil
}

func wtobWB60Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	own := func(answers map[string]identifierObservedAnswer) string {
		for _, name := range slices.Sorted(maps.Keys(answers)) {
			if commit := answers[name].BuildCommit; commit != "" {
				return commit
			}
		}
		return ""
	}
	wtobFxRowPaths(out, "WB-60", "server_build_announcements", c.B.Tables["server_build_announcements"], wtobWB60Image(own(c.W.Answers), own(c.B.Answers)))
	return nil
}

const wtobWB61Pattern = "/v1/interests/subscribe"

func wtobWB61Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodPost, wtobWB61Pattern) || c.B.Status != http.StatusOK {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-61", "$", func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return nil, nil, false, errors.New("WB-61 requires both registration answers to be objects")
		}
		if _, wHas := l["subagent_direct"]; wHas {
			return nil, nil, false, errors.New("W's registration answer carries subagent_direct, which W never answers")
		}
		v, bHas := r["subagent_direct"]
		switch {
		case !bHas:
			return nil, nil, false, errors.New("B's registration answer lacks subagent_direct, which B' answers on every registration it stores")
		case v != true:
			return nil, nil, false, fmt.Errorf("B's subagent_direct is %s, where B' answers true", wtobFxShownJSON(v))
		}
		o := maps.Clone(r)
		delete(o, "subagent_direct")
		return left, o, false, nil
	}))
	return nil
}

func wtobWB61Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobWB62Patterns = []string{"/api/v1/projects/{key}/controller", "/api/v2/projects/{key}/controller"}

func wtobWB62Pair(where string, pairs [][2]string, strict bool) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		o := maps.Clone(r)
		for _, pair := range pairs {
			member, partner := pair[0], pair[1]
			if _, wHas := l[member]; wHas {
				return nil, nil, false, fmt.Errorf("W's %s holds %s, which W's controller record has not", where, member)
			}
			v, bHas := r[member]
			switch {
			case !bHas:
				return nil, nil, false, fmt.Errorf("B's %s lacks %s, which B' holds beside %s", where, member, partner)
			case (strict || v != nil) && !jsonEqualExact(v, r[partner]):
				return nil, nil, false, fmt.Errorf("B's %s holds %s %s, not its %s %s", where, member, wtobFxShownJSON(v), partner, wtobFxShownJSON(r[partner]))
			}
			delete(o, member)
		}
		return left, o, false, nil
	}
}

var wtobWB62Rows = [][2]string{{"status_session", "session"}, {"published_status_session", "published_session"}}

func wtobWB62Images(out *identifierWToBRules, rows []r4TableRow) {
	for _, name := range []string{"before", "after"} {
		if slices.ContainsFunc(rows, func(row r4TableRow) bool { return wtobFxImage(row, name) != nil }) {
			out.Paths = append(out.Paths, wtobFxPath("WB-62", "table:project_controllers[*]."+name,
				wtobWB62Pair("project_controllers "+name+" image", wtobWB62Rows, name == "after")))
		}
	}
	if slices.ContainsFunc(rows, func(row r4TableRow) bool { return wtobFxOperation(row) == "" }) {
		out.Paths = append(out.Paths, wtobFxPath("WB-62", "table:project_controllers[*]", wtobWB62Pair("project_controllers row", wtobWB62Rows, false)))
	}
}

func wtobWB62Legacy(at string, w, h map[string]string) error {
	row, member, cut := strings.Cut(at, "].")
	i := slices.IndexFunc(wtobWB62Rows, func(pair [2]string) bool { return pair[0] == member })
	if !cut || i < 0 {
		return fmt.Errorf("WB-62 names no member %s of a project_controllers row", member)
	}
	if _, held := w[at]; held {
		return fmt.Errorf("W's row holds %s, a column W's schema lacks", member)
	}
	if got, has := h[at]; !has || got != h[row+"]."+wtobWB62Rows[i][1]] {
		return fmt.Errorf("%s is not %s, the value the migration copies into it", member, wtobWB62Rows[i][1])
	}
	return nil
}

func wtobWB62Names(body []byte) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil {
		return false
	}
	_, named := members["status_session"]
	return named
}

func wtobWB62Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if wtobWB62Names(c.Request.Body) {
		return wtobWB62Named(c, out)
	}
	record, _ := identifierDecodedBody(c.B).(map[string]any)
	if _, held := record["status_session"]; held && identifierWToBRoute(c, "", wtobWB62Patterns...) && wtobFxSucceeded(c.B) {
		pair := wtobWB62Pair("controller answer", [][2]string{{"status_session", "session"}}, false)
		out.Paths = append(out.Paths, wtobFxPath("WB-62", "$", pair))
		if key, w, b, ok := wtobKeyRows(c); ok && w["response"] != nil && b["response"] != nil {
			out.Paths = append(out.Paths, wtobFxPath("WB-62", wtobKeyPath(key, "response"), wtobWB62Stored(pair)))
		}
	}
	if _, b, ok := wtobFxObserved(c); ok {
		wtobWB62Images(out, b.Tables["project_controllers"])
	}
	return nil
}

func wtobWB62Stored(record func(left, right any) (any, any, bool, error)) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		raw, isRaw := identifierEffectBytes(r["raw"])
		wJSON, _ := l["json"].(map[string]any)
		bJSON, _ := r["json"].(map[string]any)
		if !isRaw || wJSON == nil || bJSON == nil {
			return left, right, false, nil
		}
		if _, held := bJSON["status_session"]; !held {
			return left, right, false, nil
		}
		_, stripped, _, err := record(wJSON, bJSON)
		if err != nil {
			return nil, nil, false, fmt.Errorf("B's stored answer: %w", err)
		}
		cut, _, err := identifierCutMember(slices.Clone(raw), "$.status_session")
		if err != nil {
			return nil, nil, false, fmt.Errorf("B's stored answer: %w", err)
		}
		o := maps.Clone(r)
		o["json"], o["raw"] = stripped, identifierRawJSONBytes(cut)
		return left, o, false, nil
	}
}

func wtobWB62Value(where string, values map[string]any) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		o := maps.Clone(r)
		for _, member := range slices.Sorted(maps.Keys(values)) {
			if _, wHas := l[member]; wHas {
				return nil, nil, false, fmt.Errorf("W's %s holds %s, which W's controller record has not", where, member)
			}
			if v, bHas := r[member]; !bHas || !jsonEqualExact(v, values[member]) {
				return nil, nil, false, fmt.Errorf("B's %s holds %s %s, not the body's status_session %s", where, member, wtobFxShownJSON(v), wtobFxShownJSON(values[member]))
			}
			delete(o, member)
		}
		return left, o, false, nil
	}
}

const (
	wtobWB62InvalidText = "status_session must be a non-empty session ID or null"
	wtobWB62DaemonText  = "only this project's Legion daemon can publish a controller, with its own broker credential holding legion-status"
)

func wtobWB62Named(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodPut, wtobWB62Patterns...) || c.W.Status != http.StatusOK {
		return nil
	}
	var in struct {
		Session       *string `json:"session"`
		StatusSession *string `json:"status_session"`
	}
	if err := json.Unmarshal(c.Request.Body, &in); err != nil {
		return fmt.Errorf("WB-62: read the controller write's body: %w", err)
	}
	project, _ := wtobFxParam(c.Request, "key")
	switch value := in.StatusSession; {
	case value != nil && (strings.TrimSpace(*value) == "" || strings.TrimSpace(*value) != *value):
		return wtobWB62Refusal(c, out, project, http.StatusBadRequest, "INVALID_PROJECT", wtobWB62InvalidText)
	case (in.Session != nil || value != nil) && c.Request.Credential != credUnauthenticated:
		return wtobWB62Refusal(c, out, project, http.StatusForbidden, "ROLE_HOLDER_FORBIDDEN", wtobWB62DaemonText)
	case c.B.Status != http.StatusOK:
		return fmt.Errorf("WB-62: B answered %d a daemon's write naming a well-formed status_session, which B' stores", c.B.Status)
	}
	var value any
	if in.StatusSession != nil {
		value = *in.StatusSession
	}
	answer := wtobWB62Value("controller answer", map[string]any{"status_session": value})
	out.Paths = append(out.Paths, wtobFxPath("WB-62", "$", answer))
	if key, w, b, ok := wtobKeyRows(c); ok && w["response"] != nil && b["response"] != nil {
		out.Paths = append(out.Paths, wtobFxPath("WB-62", wtobKeyPath(key, "response"), wtobWB62Stored(answer)))
	}
	if _, b, ok := wtobFxObserved(c); ok {
		rows := b.Tables["project_controllers"]
		if slices.ContainsFunc(rows, func(row r4TableRow) bool { return wtobFxImage(row, "after") != nil }) {
			out.Paths = append(out.Paths, wtobFxPath("WB-62", "table:project_controllers[*].after",
				wtobWB62Value("project_controllers after image", map[string]any{"status_session": value, "published_status_session": value})))
		}
		if slices.ContainsFunc(rows, func(row r4TableRow) bool { return wtobFxImage(row, "before") != nil }) {
			out.Paths = append(out.Paths, wtobFxPath("WB-62", "table:project_controllers[*].before", wtobWB62Pair("project_controllers before image", wtobWB62Rows, false)))
		}
	}
	return nil
}

func wtobWB62Refusal(c *identifierWToBCase, out *identifierWToBRules, project string, status int, code, text string) error {
	if c.B.Status != status {
		return fmt.Errorf("WB-62: B answered %d a controller write naming status_session, where B' refuses it %d %s", c.B.Status, status, code)
	}
	want := map[string]any{"code": code, "error": text}
	rule := wtobRule("WB-62")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusOK, RightStatus: status}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		record, _ := left.(map[string]any)
		if _, held := record["session"]; !held || record["session"] != nil {
			return nil, nil, false, errors.New("WB-62 requires W's 200 to be its controller record of a null session")
		}
		if !jsonEqualExact(right, want) {
			return nil, nil, false, fmt.Errorf("WB-62 requires B's exact %d %s refusal", status, code)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-62"})
		return nil, nil, true, nil
	}
	rule.HeaderChecks["Content-Length"] = wtobHeader("WB-62", "Content-Length", []string{fmt.Sprint(len(c.W.Body))}, []string{fmt.Sprint(len(c.B.Body))})
	out.Answer = append(out.Answer, rule)
	if w, b, ok := wtobFxObserved(c); ok {
		if rows := b.Tables["project_controllers"]; len(rows) > 0 {
			return fmt.Errorf("WB-62: B's refusal wrote project_controllers row %s", rows[0].Key)
		}
		var rows []string
		for _, row := range w.Tables["project_controllers"] {
			image := wtobFxRowImage(row)
			if wtobFxText(image["project_key"]) != project || image["session"] != nil {
				return fmt.Errorf("WB-62: W's window wrote project_controllers row %s, not its write of project %s's null session", row.Key, project)
			}
			rows = append(rows, row.Key)
		}
		if len(rows) > 0 {
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-62", Source: "WB-62: W's controller write that B refused", Side: 0, Table: "project_controllers", Rows: rows})
		}
	}
	if key, _, _, ok := wtobKeyRows(c); ok {
		out.Paths = append(out.Paths, wtobWB62KeyRow(r4TableLocation("request_keys", key, "after").canonicalPath(), status, want))
	}
	return nil
}

func wtobWB62KeyRow(at string, status int, want map[string]any) identifierWToBPathRule {
	rule := wtobRule("WB-62")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		w, wOK := left.(map[string]any)
		b, bOK := right.(map[string]any)
		if !wOK || !bOK {
			return nil, nil, false, errors.New("WB-62 requires both key rows")
		}
		wStatus, _ := w["status"].(json.Number)
		bStatus, _ := b["status"].(json.Number)
		bResponse, _ := b["response"].(map[string]any)
		bRaw, _ := identifierEffectBytes(bResponse["raw"])
		stored, err := decodeStrictJSON(bRaw)
		switch {
		case wStatus.String() != "200":
			return nil, nil, false, errors.New("WB-62 requires W's row to keep its 200")
		case bStatus.String() != fmt.Sprint(status) || b["committed_at"] != nil || b["recovery"] != nil:
			return nil, nil, false, fmt.Errorf("WB-62 requires B's row to keep its %d refusal, not committed, with no recovery point", status)
		case err != nil || !jsonEqualExact(stored, want) || !jsonEqualExact(bResponse["json"], want):
			return nil, nil, false, errors.New("WB-62 requires B's stored response to be its refusal")
		}
		normal := maps.Clone(b)
		normal["status"], normal["response"], normal["committed_at"], normal["recovery"] = w["status"], w["response"], w["committed_at"], w["recovery"]
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: "WB-62"})
		return w, normal, false, nil
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

func wtobWB62Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	wtobWB62Images(out, c.B.Tables["project_controllers"])
	return nil
}

func wtobWB63Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	return wtobFxBOnlyAnswer(c, out, "WB-63")
}

func wtobWB63Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxBOnlyObservation(c, out, "WB-63")
}

var wtobWB64Series = []string{"envoy_dispatch_document_replacements_unguarded_total", "envoy_dispatch_document_repairs_total"}

func wtobWB64Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB64Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	w, b := c.W.Logs[wtobFxMetricsStream], c.B.Logs[wtobFxMetricsStream]
	if len(w) != 1 || len(b) != 1 {
		return nil
	}
	var taken []string
	for _, series := range wtobWB64Series {
		value, bHas := b[0].Attrs[series]
		if _, wHas := w[0].Attrs[series]; !bHas || wHas {
			continue
		}
		if wtobFxText(value) != "0" {
			return fmt.Errorf("WB-64: log:%s: B's %s is %s where W's scrape has no sample of it: a count, not the declaration's 0", wtobFxMetricsStream, series, wtobFxShownJSON(value))
		}
		taken = append(taken, series)
	}
	if len(taken) > 0 {
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-64", Source: "B's counters declared at 0", Side: 1,
			Stream: wtobFxMetricsStream, Lines: []int{0}, Attrs: taken})
	}
	return nil
}

var wtobWB65Routes = []identifierWToBRouteKey{{http.MethodPost, "/api/v1/asks/{id}/resolve"}, {http.MethodPut, "/api/v2/asks/{id}/state"}}

func wtobWB65Closes(c *identifierWToBCase) bool {
	if !wtobOnRoutes(c, wtobWB65Routes) || c.Request.Credential != credPersonalPerson && c.Request.Credential != credBrokerPerson {
		return false
	}
	if c.Request.Pattern != "/api/v2/asks/{id}/state" {
		return true
	}
	var body struct {
		State string `json:"state"`
	}
	return json.Unmarshal(c.Request.Body, &body) == nil && (body.State == "resolved" || body.State == "retracted")
}

func wtobWB65Actor(a, b, author any) (bool, error) {
	w, _ := a.(map[string]any)
	r, _ := b.(map[string]any)
	if w == nil || r == nil || jsonEqualExact(a, b) || w["kind"] != "session" {
		return false, nil
	}
	session, person := wtobFxText(w["id"]), model.CanonicalLogin(wtobFxPersonLogin)
	act, _ := r["act"].(map[string]any)
	asker, _ := author.(map[string]any)
	switch {
	case r["kind"] != "user" || wtobFxText(r["id"]) != person:
		return false, fmt.Errorf("B's actor %s is not the person %s", wtobFxShownJSON(b), person)
	case wtobFxText(act["session"]) != strings.TrimSpace(session):
		return false, fmt.Errorf("B's actor's act names session %s, not %s, the session W records, trimmed", wtobFxShownJSON(act["session"]), strings.TrimSpace(session))
	case asker != nil && asker["kind"] == "session" && wtobFxText(asker["id"]) == session:
		return false, errors.New("B records the person on a close of the session's own ask, which B' records as the session")
	}
	return true, nil
}

func wtobWB65At(path []string, applies func(map[string]any) bool, author func(map[string]any) any) func(left, right any) (any, any, bool, error) {
	get := func(m map[string]any) any {
		var v any = m
		for _, k := range path {
			o, _ := v.(map[string]any)
			v = o[k]
		}
		return v
	}
	return func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		if l == nil || r == nil || applies != nil && !applies(r) {
			return left, right, false, nil
		}
		var asker any
		if author != nil {
			asker = author(r)
		}
		ok, err := wtobWB65Actor(get(l), get(r), asker)
		if err != nil {
			return nil, nil, false, fmt.Errorf("WB-65: %w", err)
		}
		if !ok {
			return left, right, false, nil
		}
		return left, wtobWB65Set(r, path, get(l)), false, nil
	}
}

func wtobWB65Set(m map[string]any, path []string, v any) map[string]any {
	o := maps.Clone(m)
	if len(path) == 1 {
		o[path[0]] = v
		return o
	}
	inner, _ := o[path[0]].(map[string]any)
	o[path[0]] = wtobWB65Set(inner, path[1:], v)
	return o
}

func wtobWB65Stored(author func(map[string]any) any) func(left, right any) (any, any, bool, error) {
	actor := wtobWB65At([]string{"resolution", "actor"}, nil, author)
	return func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		lRaw, lok := l["raw"].(identifierRawJSONBytes)
		rRaw, rok := r["raw"].(identifierRawJSONBytes)
		if !lok || !rok {
			return left, right, false, nil
		}
		_, decoded, _, err := actor(l["json"], r["json"])
		if err != nil {
			return nil, nil, false, err
		}
		if jsonEqualExact(decoded, r["json"]) {
			return left, right, false, nil
		}
		raw, err := wtobWB65StoredActor(lRaw, rRaw)
		if err != nil {
			return nil, nil, false, fmt.Errorf("WB-65: B's stored answer: %w", err)
		}
		o := maps.Clone(r)
		o["json"], o["raw"] = decoded, identifierRawJSONBytes(raw)
		return left, o, false, nil
	}
}

func wtobWB65StoredActor(lRaw, rRaw []byte) ([]byte, error) {
	lResolution, err := wtobFxMemberBytes(lRaw, "resolution")
	if err != nil {
		return nil, err
	}
	lActor, err := wtobFxMemberBytes(lResolution, "actor")
	if err != nil {
		return nil, err
	}
	rResolution, err := wtobFxMemberBytes(rRaw, "resolution")
	if err != nil {
		return nil, err
	}
	if rResolution, err = wtobFxSetMemberBytes(rResolution, "actor", lActor); err != nil {
		return nil, err
	}
	return wtobFxSetMemberBytes(rRaw, "resolution", rResolution)
}

func wtobWB65Refusal(c *identifierWToBCase, out *identifierWToBRules) (bool, error) {
	named, _ := wtobFxQuery(c.Request, "session")
	named = strings.TrimSpace(named)
	if c.Request.Credential != credBrokerPerson || c.B.Status != http.StatusForbidden || named == "" || named == c.Request.ProvedSession {
		return false, nil
	}
	want := map[string]any{"code": "ACTOR_SESSION_MISMATCH", "error": wtobWB30BSessionMismatchText}
	if got := identifierDecodedBody(c.B); !jsonEqualExact(got, want) {
		return true, fmt.Errorf("WB-65: B's refusal is %s, where actingPerson refuses %s", wtobFxShownJSON(got), wtobFxShownJSON(want))
	}
	if !wtobFxSucceeded(c.W) {
		return true, fmt.Errorf("WB-65: W answers %d, where W closes the ask as the token's session", c.W.Status)
	}
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return true, errors.New("WB-65: a side's request effects were not observed")
	}
	closes := wtobWB65Resolved(w)
	if len(closes) != 1 {
		return true, fmt.Errorf("WB-65: W's window appended %d ask.resolved events, where its close appends one", len(closes))
	}
	if actor, _ := wtobFxImage(closes[0], "after")["actor"].(map[string]any); actor["kind"] != "session" || wtobFxText(actor["id"]) != c.Request.ProvedSession {
		return true, fmt.Errorf("WB-65: W's close is acted by %s, not the session the token proved, %s", wtobFxShownJSON(actor), c.Request.ProvedSession)
	}
	for _, table := range slices.Sorted(maps.Keys(w.Tables)) {
		if rows := w.Tables[table]; table != "dpop_proofs" && len(rows) > 0 {
			keys := make([]string, 0, len(rows))
			for _, row := range rows {
				keys = append(keys, row.Key)
			}
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-65", Source: "W's close of the ask B refused", Side: 0, Table: table, Rows: keys})
		}
	}
	if n := len(w.Calls["nats"]); n > 0 {
		published := make([]int, n)
		for i := range published {
			published[i] = i
		}
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-65", "W's publishes of the close B refused", 0, "nats", published, w, "nats_stream_head"))
	}
	if n := len(b.Calls["nats"]); n > 0 {
		return true, fmt.Errorf("WB-65: B's refusal made %d nats calls", n)
	}
	for _, table := range slices.Sorted(maps.Keys(b.Tables)) {
		rows := b.Tables[table]
		switch {
		case table == "dpop_proofs" || table == "session_owners" || len(rows) == 0:
		case table != "request_keys" || c.Request.IdempotencyKey == "" || len(rows) != 1:
			return true, fmt.Errorf("WB-65: B's refusal changed %s row %s", table, rows[0].Key)
		default:
			after := wtobFxImage(rows[0], "after")
			response, _ := after["response"].(map[string]any)
			raw, _ := response["raw"].(identifierRawJSONBytes)
			if status, _ := wtobFxInt(after["status"]); status != http.StatusForbidden || !slices.Equal([]byte(raw), c.B.Body) {
				return true, fmt.Errorf("WB-65: B's key row %s does not hold the 403 B sent", rows[0].Key)
			}
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-65", Source: "B's key row of its refusal", Side: 1, Table: table, Rows: []string{rows[0].Key}})
		}
	}
	rule := wtobRule("WB-65")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: http.StatusForbidden}
	rule.UnwrapBody = func(_, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if !jsonEqualExact(right, want) {
			return nil, nil, false, fmt.Errorf("WB-65 requires B's refusal to be %s", wtobFxShownJSON(want))
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-65"})
		return nil, nil, true, nil
	}
	vary := wtobVaryLines
	if c.Origin == wtobReplayFresh {
		vary = wtobVaryMerged
	}
	rule.HeaderChecks["Vary"] = wtobHeader("WB-65", "Vary", wtobVaryLines, vary)
	out.Answer = append(out.Answer, rule)
	return true, nil
}

func wtobWB65Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobWB65Closes(c) {
		return nil
	}
	if refused, err := wtobWB65Refusal(c, out); refused || err != nil {
		return err
	}
	author := func(image map[string]any) any { return image["author"] }
	if wtobFxSucceeded(c.B) && len(c.B.Body) > 0 {
		out.Paths = append(out.Paths, wtobFxPath("WB-65", "$", wtobWB65At([]string{"resolution", "actor"}, nil, author)))
	}
	if key, _, stored, keyed := wtobKeyRows(c); keyed && c.Origin == wtobReplayFresh && wtobFxSucceeded(c.B) && stored["response"] != nil {
		out.Paths = append(out.Paths, wtobFxPath("WB-65", wtobKeyPath(key, "response"), wtobWB65Stored(author)))
	}
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	after := func(table string) bool {
		return slices.ContainsFunc(b.Tables[table], func(row r4TableRow) bool { return wtobFxImage(row, "after") != nil })
	}
	if after("asks") {
		out.Paths = append(out.Paths, wtobFxPath("WB-65", "table:asks[*].after", wtobWB65At([]string{"resolution", "actor"}, nil, author)))
	}
	if after("graph_tuples") {
		out.Paths = append(out.Paths, wtobFxPath("WB-65", "table:graph_tuples[*].after", wtobWB65At([]string{"who"}, nil, nil)))
	}
	return wtobWB65Event(w, b, out)
}

func wtobWB65Resolved(d *identifierRequestEffectDelta) []r4TableRow {
	return slices.DeleteFunc(wtobFxAdded(d, "events"), func(row r4TableRow) bool { return wtobFxImage(row, "after")["type"] != "ask.resolved" })
}

func wtobWB65Event(w, b *identifierRequestEffectDelta, out *identifierWToBRules) error {
	wRows, bRows := wtobWB65Resolved(w), wtobWB65Resolved(b)
	if len(wRows) != 1 || len(bRows) != 1 {
		return nil
	}
	wEvent, bEvent := wtobFxImage(wRows[0], "after"), wtobFxImage(bRows[0], "after")
	ok, err := wtobWB65Actor(wEvent["actor"], bEvent["actor"], nil)
	if err != nil || !ok {
		if err != nil {
			err = fmt.Errorf("WB-65: %w", err)
		}
		return err
	}
	wActor, _ := wEvent["actor"].(map[string]any)
	session := wtobFxText(wActor["id"])
	if wEvent["notify"] != false || bEvent["notify"] != true {
		return fmt.Errorf("WB-65: B's ask.resolved holds notify %v and W's %v, where the person's event notifies and the session's does not", bEvent["notify"], wEvent["notify"])
	}
	wDests, _ := wtobFxDestinations(wEvent["published_destinations"])
	bDests, _ := wtobFxDestinations(bEvent["published_destinations"])
	for _, dest := range wDests {
		if !slices.Contains(bDests, dest) {
			return fmt.Errorf("WB-65: W's ask.resolved reaches %s, which B's does not", dest)
		}
	}
	id := wtobFxEventID(bEvent)
	owner := slices.IndexFunc(b.Calls["nats"], func(call map[string]any) bool {
		return len(bDests) > 0 && call["subject"] == bDests[0] && wtobFxCallEvent(call) == id
	})
	_, keyed, keyedOK := wtobFxProjectSubject(bEvent, wtobFxIssueProjects(b))
	routed := map[string]bool{}
	var copies []int
	for _, dest := range bDests {
		if slices.Contains(wDests, dest) || keyedOK && dest == keyed {
			continue
		}
		copied := slices.IndexFunc(b.Calls["nats"], func(call map[string]any) bool { return call["subject"] == dest && wtobFxCallEvent(call) == id })
		if owner < 0 || copied < 0 {
			return fmt.Errorf("WB-65: B's ask.resolved reaches %s, and B's window holds no copy of it there beside its owner publish", dest)
		}
		if err := wtobFxCopyOf("B's routed copy on "+dest, "its owner publish", b.Calls["nats"][owner], b.Calls["nats"][copied], "dispatch-"+id, dest); err != nil {
			return fmt.Errorf("WB-65: %w", err)
		}
		copies = append(copies, copied)
		routed[dest] = true
	}
	if len(copies) > 0 {
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-65", "B's routed copies of the person's notifying ask.resolved", 1, "nats", copies, b, "nats_stream_head"))
	}
	if n := len(b.Tables["issue_sessions"]); n > 0 {
		return fmt.Errorf("WB-65: B's window changed %d issue_sessions rows, where the person's event adds none", n)
	}
	if rows := w.Tables["issue_sessions"]; len(rows) > 0 {
		issued := wtobFxImage(rows[0], "after")
		firstAt, firstOK := wtobFxTime(issued["first_at"])
		createdAt, createdOK := wtobFxTime(wEvent["created_at"])
		if len(rows) != 1 || wtobFxOperation(rows[0]) != "added" || len(issued) != 3 || issued["issue_key"] != wEvent["issue_key"] || issued["session_id"] != session ||
			!firstOK || !createdOK || !firstAt.Equal(createdAt) {
			return errors.New("WB-65 requires W's window to add at most the one issue_sessions row of the ask's issue and the closing session at its ask.resolved's created_at")
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-65", Source: "W's issue_sessions row of the closing session", Side: 0, Table: "issue_sessions", Rows: []string{rows[0].Key}})
	}
	out.Paths = append(out.Paths,
		wtobFxPath("WB-65", "table:events[*].after", func(left, right any) (any, any, bool, error) {
			l, _ := left.(map[string]any)
			r, _ := right.(map[string]any)
			if l == nil || r == nil || l["type"] != "ask.resolved" || r["type"] != "ask.resolved" {
				return left, right, false, nil
			}
			o := wtobWB65Set(r, []string{"actor"}, l["actor"])
			o["notify"] = l["notify"]
			if dests, text := wtobFxDestinations(r["published_destinations"]); !text {
				kept := []any{}
				for _, dest := range dests {
					if !routed[dest] {
						kept = append(kept, dest)
					}
				}
				o["published_destinations"] = kept
			}
			if lResolution, _ := wtobFxMemberAt(l, "$.payload.resolution").(map[string]any); lResolution != nil {
				o = wtobWB65Set(o, []string{"payload", "resolution", "actor"}, lResolution["actor"])
			}
			return left, o, false, nil
		}),
		wtobFxPath("WB-65", "effect:nats-calls[*].data", func(left, right any) (any, any, bool, error) {
			lData, lok := wtobFxOpenData(left)
			rData, rok := wtobFxOpenData(right)
			if !lok || !rok {
				return left, right, false, nil
			}
			lEvent, lText, lok := lData.event()
			rEvent, rText, rok := rData.event()
			if !lok || !rok || lEvent["type"] != "ask.resolved" || rEvent["type"] != "ask.resolved" {
				return left, right, false, nil
			}
			if _, has := rData.env["source_session"]; has || lData.env["source_session"] != session {
				return nil, nil, false, errors.New("WB-65 requires W's envelope's source_session to be the closing session and B's to carry none")
			}
			text, err := wtobWB65AsW(lText, rText)
			if err != nil {
				return nil, nil, false, fmt.Errorf("WB-65: B's envelope: %w", err)
			}
			if err := rData.set("payload", string(text)); err != nil {
				return nil, nil, false, err
			}
			if err := lData.cut("source_session"); err != nil {
				return nil, nil, false, err
			}
			return lData.value(), rData.value(), false, nil
		}))
	return nil
}

func wtobWB65AsW(lText, rText []byte) ([]byte, error) {
	text := rText
	for _, member := range []string{"actor", "notify"} {
		value, err := wtobFxMemberBytes(lText, member)
		if err == nil {
			text, err = wtobFxSetMemberBytes(text, member, value)
		}
		if err != nil {
			return nil, err
		}
	}
	var lActor, rPayload, rResolution []byte
	lPayload, err := wtobFxMemberBytes(lText, "payload")
	if err == nil {
		var lResolution []byte
		if lResolution, err = wtobFxMemberBytes(lPayload, "resolution"); err == nil {
			lActor, err = wtobFxMemberBytes(lResolution, "actor")
		}
	}
	if err == nil {
		if rPayload, err = wtobFxMemberBytes(text, "payload"); err == nil {
			rResolution, err = wtobFxMemberBytes(rPayload, "resolution")
		}
	}
	if err == nil {
		if rResolution, err = wtobFxSetMemberBytes(rResolution, "actor", lActor); err == nil {
			if rPayload, err = wtobFxSetMemberBytes(rPayload, "resolution", rResolution); err == nil {
				text, err = wtobFxSetMemberBytes(text, "payload", rPayload)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return text, nil
}

func wtobWB65Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobWB66Prefixes = []string{"/api/v1/asks/{id}", "/api/v2/asks/{id}"}

var wtobWB66Callers = map[identifierCredentialKind][2]string{credPersonCookie: {"user", wtobFxPersonLogin}}

func wtobWB66Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB66Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		name, isAccess := strings.CutPrefix(stream, "access|")
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		if !isAccess || len(w) != 1 || len(b) != 1 || w[0].Attrs["caller_kind"] == b[0].Attrs["caller_kind"] && w[0].Attrs["caller"] == b[0].Attrs["caller"] {
			continue
		}
		request := c.Requests[name]
		wa, wHas := c.W.Answers[name]
		ba, bHas := c.B.Answers[name]
		if ba.Sent != nil && request.Pattern == "" {
			request.Pattern, request.Credential = ba.Sent.Pattern, ba.Sent.Credential
		}
		if !slices.ContainsFunc(wtobWB66Prefixes, func(p string) bool { return request.Pattern == p || strings.HasPrefix(request.Pattern, p+"/") }) {
			continue
		}
		want, stated := wtobWB66Callers[request.Credential]
		switch {
		case !wHas || !bHas || wa.Status != ba.Status || wa.Status < 400 || wa.Status > 499:
			return fmt.Errorf("WB-66: log:%s: the request is answered %d on W and %d on B, where the entry takes the caller of one 4xx refusal on both", stream, wa.Status, ba.Status)
		case w[0].Attrs["caller_kind"] != "anonymous" || w[0].Attrs["caller"] != "":
			return fmt.Errorf("WB-66: log:%s: W's line names caller_kind %v caller %v, where W's handler refuses before it notes a caller", stream, w[0].Attrs["caller_kind"], w[0].Attrs["caller"])
		case !stated:
			return fmt.Errorf("WB-66: log:%s: B's line names a caller for a %s credential, which the entry states no caller for", stream, request.Credential)
		case b[0].Attrs["caller_kind"] != want[0] || b[0].Attrs["caller"] != want[1]:
			return fmt.Errorf("WB-66: log:%s: B's line names caller_kind %v caller %v, not the request's own credential's %s %s", stream, b[0].Attrs["caller_kind"], b[0].Attrs["caller"], want[0], want[1])
		}
		for _, attr := range []string{"caller_kind", "caller"} {
			out.Paths = append(out.Paths, wtobFxPath("WB-66", "log:"+stream+"[*]."+attr, func(any, any) (any, any, bool, error) { return nil, nil, true, nil }))
		}
	}
	return nil
}

func wtobWB69Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		for i := range w {
			if _, wHas := w[i].Attrs[identifierAccessRequestStartedAt]; wHas && wtobFxLine(w[i], "INFO", identifierAccessLogMessage) {
				return fmt.Errorf("WB-69: log:%s line %d: W's access line names its request's start, which W never writes", stream, i)
			}
		}
		if len(w) != len(b) {
			continue
		}
		var lines []int
		for i := range b {
			value, bHas := b[i].Attrs[identifierAccessRequestStartedAt]
			if !bHas || !wtobFxLine(b[i], "INFO", identifierAccessLogMessage) || !wtobFxLine(w[i], "INFO", identifierAccessLogMessage) {
				continue
			}
			win := b[i].Window
			if win.Start.IsZero() && win.End.IsZero() {
				win = c.B.Window
			}
			if at, err := time.Parse(time.RFC3339Nano, wtobFxText(value)); err != nil || !win.contains(at) {
				return fmt.Errorf("WB-69: log:%s line %d: B's request_started_at %s is no time inside B's window of the line", stream, i, wtobFxShownJSON(value))
			}
			lines = append(lines, i)
		}
		if len(lines) > 0 {
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-69", Source: "the access line's start of its request under test hooks", Side: 1,
				Stream: stream, Lines: lines, Attrs: []string{identifierAccessRequestStartedAt}})
		}
	}
	return nil
}

func wtobWB69Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

var wtobWB70Routes = []identifierWToBRouteKey{{http.MethodPost, "/api/v1/issues/{key}/handoffs/{phase}"}, {http.MethodPost, "/api/v2/issues/{key}/handoffs"}}

func wtobWB70Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	var body map[string]any
	if !wtobOnRoutes(c, wtobWB70Routes) || json.Unmarshal(c.Request.Body, &body) != nil {
		return nil
	}
	if _, named := body["step_session"]; named {
		return nil
	}
	if _, b, ok := wtobFxObserved(c); ok && slices.ContainsFunc(b.Tables["handoffs"], wtobWB52Stamped([]string{"step_session"})) {
		out.Paths = append(out.Paths, wtobFxPath("WB-70", "table:handoffs[*]", wtobWB70Row))
	}
	return nil
}

func wtobWB70Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

func wtobWB70Row(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	o := maps.Clone(r)
	for _, name := range []string{"before", "after"} {
		lImage, _ := l[name].(map[string]any)
		rImage, _ := r[name].(map[string]any)
		v, bHas := rImage["step_session"]
		if lImage == nil || !bHas {
			continue
		}
		if _, wHas := lImage["step_session"]; wHas {
			return nil, nil, false, errors.New("WB-70: W's handoffs row holds step_session, a column W's schema lacks")
		}
		if v != nil {
			return nil, nil, false, fmt.Errorf("WB-70: B's handoffs %s image holds step_session %s, where a handoff whose body names none stores null", name, wtobFxShownJSON(v))
		}
		o[name] = wtobWithout(rImage, "step_session")
	}
	return left, o, false, nil
}

const wtobWB79Pattern = "/api/v1/issues/{key}/claim"

func wtobWB79Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB79Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		name, isAccess := strings.CutPrefix(stream, "access/")
		if !isAccess {
			name, isAccess = strings.CutPrefix(stream, "access|")
		}
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		if !isAccess || len(w) != 1 || len(b) != 1 || !wtobFxLine(w[0], "INFO", identifierAccessLogMessage) || !wtobFxLine(b[0], "INFO", identifierAccessLogMessage) {
			continue
		}
		wKind, wCaller := wtobFxText(w[0].Attrs["caller_kind"]), wtobFxText(w[0].Attrs["caller"])
		bKind, bCaller := wtobFxText(b[0].Attrs["caller_kind"]), wtobFxText(b[0].Attrs["caller"])
		if wKind == bKind && wCaller == bCaller {
			continue
		}
		sent, wSent := c.B.Answers[name].Sent, c.W.Answers[name].Sent
		if sent == nil || sent.Method != http.MethodDelete || sent.Pattern != wtobWB79Pattern {
			continue
		}
		var body struct {
			Actor *struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
		}
		_, wCredential := w[0].Attrs["credential"]
		switch {
		case sent.Credential != credSharedAgent:
			return fmt.Errorf("WB-79: log:%s: the release was sent with the %s credential, where the entry takes the shared agent token's", stream, sent.Credential)
		case sent.IdempotencyKey != "":
			return fmt.Errorf("WB-79: log:%s: the release is keyed, where the key's layer carries the caller it resolved on both builds", stream)
		case wSent == nil || string(wSent.Body) != string(sent.Body):
			return fmt.Errorf("WB-79: log:%s: W and B were not sent one body", stream)
		case json.Unmarshal(sent.Body, &body) != nil || body.Actor == nil || body.Actor.Kind != "session" || body.Actor.ID == "":
			return fmt.Errorf("WB-79: log:%s: the release's body names no session actor", stream)
		case wKind != "shared-token" || wCaller != "" || wCredential:
			return fmt.Errorf("WB-79: log:%s: W's line names caller_kind %q caller %q, where W's second resolution notes the shared token alone", stream, wKind, wCaller)
		case bKind != "session" || bCaller != body.Actor.ID:
			return fmt.Errorf("WB-79: log:%s: B's line names caller_kind %q caller %q, not the session %q the release's body named", stream, bKind, bCaller, body.Actor.ID)
		case wtobFxText(b[0].Attrs["credential"]) != "shared-token":
			return fmt.Errorf("WB-79: log:%s: B's line names credential %q, not shared-token", stream, wtobFxText(b[0].Attrs["credential"]))
		}
		for attr, pair := range map[string][2]string{"caller_kind": {wKind, bKind}, "caller": {wCaller, bCaller}} {
			out.Paths = append(out.Paths, wtobFxPath("WB-79", "log:"+stream+"[*]."+attr, func(left, right any) (any, any, bool, error) {
				if wtobFxText(left) != pair[0] || wtobFxText(right) != pair[1] {
					return nil, nil, false, fmt.Errorf("WB-79: %s %q and %q are not the release's %q and %q", attr, wtobFxText(left), wtobFxText(right), pair[0], pair[1])
				}
				return nil, nil, true, nil
			}))
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-79", Source: "the credential of the session B's release names", Side: 1,
			Stream: stream, Lines: []int{0}, Attrs: []string{"credential"}})
	}
	return nil
}
