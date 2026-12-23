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

// The entries of the W-to-B list for main's tip ccd91893fa34555c182f7d76a900ce083359971d (B'), WB-54
// to WB-66, and WB-70. Each cite "at B ccd91893" is a line of that commit.

// wtobFxPersonLogin is the person each stack signs in and mints its personal tokens for, and
// wtobFxBrokerSession the session the harness's broker person token proves (idRefPersonEmail and
// idRefBrokerSession of the e2e build), which a builder compiled without it names.
const (
	wtobFxPersonLogin   = "ada@example.test"
	wtobFxBrokerSession = "0195d1a0-3242-7000-8000-00000000e2e2"
)

// wtobFxRowPaths adds a path rule of entry for each form B's rows of table take: before and after
// images of a request-effect delta's rows, and the columns of an R4 snapshot's rows.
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

// ---- WB-54: B' names a personal token's expiry on each answer to it ----

// wtobWB54Header is the header B' names a personal token's expiry in (tokenExpiresHeader,
// api/agent_tokens.go:571 at B ccd91893).
const wtobWB54Header = "Dispatch-Token-Expires"

// wtobFxPresentedToken is B's window's row of the personal token the request presented, the one
// the stack minted for its credential: idref-person or idref-settings of agent_tokens for a
// personal token, and idref-read of agent_read_tokens for a read token.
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

// wtobWB54Answer permits B's Dispatch-Token-Expires on the answer to a request that presented a
// personal token, where W's answer has none: one line, an RFC 3339 time equal to the expires_at of
// B's row of that token, which the limited-token gate names before any answer, a refusal's too
// (nameTokenExpiry, api/agent_tokens.go:579-583, called at api/server.go:2688 at B ccd91893). The
// token is the one the request's Authorization presented, whatever credential kind the harness
// sent it under (an approval's personal token rides in the request's own headers), and its expiry
// is B's row of it, read by the token's hash as the request was sent (identifierSentRequest.Token).
// A replay of a key W kept carries it too, since W's kept headers hold none to copy over the
// gate's (api/request_keys.go:1500 at B ccd91893). B's request_keys row of the case's key keeps the
// same line with the answer (wtobWB54StoredRule), except a refused write's, which WB-11b and
// wtobKeptAnswerRow judge whole (wtobWB54StoredLine). The header on W, two lines or another time
// fails naming WB-54, and so does a token whose row was not read; on an answer to a request whose
// Authorization presents no personal token the header and its kept copy stay a difference no entry
// names.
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

// wtobWB54StoredRule holds the Dispatch-Token-Expires that B's request_keys row at at keeps with
// its answer to one line, expires, where W's row keeps none, and hands on B's headers without it.
// The keyed layer keeps a clone of the writer's headers, which the gate named the expiry on before
// the keyed layer ran (keyedAnswer.Header and settleRequestKey, api/request_keys.go:2030-2034,1763,
// 1780-1782; the gate outside the keyed layer, api/server.go:1590 and :1479 at B ccd91893).
func wtobWB54StoredRule(at, expires string) identifierWToBPathRule {
	rule := wtobRule("WB-54")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		newLeft, newRight, err := wtobStoredHeaders("WB-54", left, right, map[string][]string{wtobWB54Header: {expires}}, res, at)
		return newLeft, newRight, false, err
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

// wtobWB54StoredLine holds value, the Dispatch-Token-Expires a kept row stores, to one line: the
// expiry of B's row of the token the request presented (identifierSentRequest.Token).
func wtobWB54StoredLine(value any, token identifierSentToken) error {
	if token.Unread != "" {
		return fmt.Errorf("WB-54: a kept row stores a token expiry, and B's row of the token the request presented was not read: %s", token.Unread)
	}
	if lines, _ := wtobFxStrings(value); token.Expires == "" || !slices.Equal(lines, []string{token.Expires}) {
		return fmt.Errorf("WB-54: the kept row stores %s %q, where the token the request presented expires %q", wtobWB54Header, lines, token.Expires)
	}
	return nil
}

// wtobWB54Rule holds B's Dispatch-Token-Expires to want, written wantText, where W's answer has
// none.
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

// wtobWB54Observation holds the Dispatch-Token-Expires each request_keys row of B's R4 tables keeps
// to the expiry of B's row of the token presented by the request that wrote the row: the answer of
// B's observation sent under the row's idempotency key (identifierSentRequest.Token). A row whose
// key no answer of B's sent, or under which two tokens were presented, or whose token's row was not
// read, fails naming WB-54; a row whose request presented no personal token keeps the header a
// difference.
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

// ---- WB-55: B' token answers and rows carry expires_at ----

// wtobWB55Days is how long after its mint a token whose mint named no expiry works on B': the
// column's default, now() + interval '90 days', taken in the insert that takes created_at's default
// now() (store/migrations/20261222114300_agent_token_expiry.up.sql:27-30 at B ccd91893).
const wtobWB55Days = 90

// wtobWB55Prefixes are the agent-token routes, each with the routes below it, whose answers carry a
// token (model.AgentToken, model/model.go:456-465 at B ccd91893).
var wtobWB55Prefixes = []string{"/api/v1/me/agent-tokens", "/api/v2/me/agent-tokens"}

func wtobWB55Route(pattern string) bool {
	return slices.ContainsFunc(wtobWB55Prefixes, func(prefix string) bool { return pattern == prefix || strings.HasPrefix(pattern, prefix+"/") })
}

// wtobWB55Named is the expires_at the request's mint body names, nil where the request is no mint
// (POST /api/v{1,2}/me/agent-tokens) or names none (createAgentTokenInput, api/agent_tokens.go:121-132
// at B ccd91893).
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

// wtobWB55Expiry holds the expires_at of a token object or row image to B's mechanism: 90 days
// after its created_at, or, where named, the time the mint's body named, which Postgres keeps to
// the microsecond.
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

// wtobWB55Body takes expires_at out of each token of B's agent-token answer, an object with a
// prefix, where W's object at the same place lacks it, held to wtobWB55Expiry: the answer's root
// to the expiry the mint's body named where it named one, every other token to its created_at.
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

// wtobWB55Image takes expires_at out of B's image of a row of table, where W's image lacks it,
// held to wtobWB55Expiry: 90 days after the row's created_at, or the time the window's mint named;
// or, for a row the database held before B's migrations ran on it, to wtobWB55Migrated with
// migrated, the span of the process that ran them (identifierRequestEffectDelta.MigratedAt).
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

// wtobWB55ComparedRows is B's rows of a token table that the comparison holds to W's: a row whose
// only change is its last use leaves the comparison where W's window changed no row of the same
// token, one owner's token of one name (dropOneSidedTokenUses, bindFixtureTokens), so no rule
// judges its images.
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

// wtobWB55Migrated holds the expires_at of a token row the database held before B's migration
// 20261222114300 ran on it to the column's default as the migration took it: its own now() + 90
// days, the same instant for every row (store/migrations/20261222114300_agent_token_expiry.up.sql:28,30
// at B ccd91893). That instant lies inside migrated, from the launch of the process that ran the
// migration to its first healthy answer, and after the row's created_at.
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

// wtobWB55Stored takes expires_at out of the token B's keyed agent-token write stored in its key's
// row, {raw, json}, where W's stored token lacks it, held as the answer's is (wtobWB55Body): from
// the JSON and from the raw bytes. settleRequestKey stores the answer the handler wrote
// (api/request_keys.go:1748-1784 at B ccd91893), the token with its expires_at (agentTokenColumns,
// api/agent_tokens.go:34).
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

// wtobWB55Answer permits B's expires_at in its agent-token answers (wtobWB55Body) and in its
// window's agent_tokens and agent_read_tokens images (wtobWB55Image), which W's answers and schema
// lack: B's migration adds the column, its mint takes the default or the named expiry
// (api/agent_tokens.go:55-58,174-188 at B ccd91893), and its token answers carry it
// (agentTokenColumns, :34; model.AgentToken.ExpiresAt, model/model.go:464).
func wtobWB55Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	named := wtobWB55Named(c)
	// A HEAD's tokens are in its paired GET, which the comparison compares under these rules
	// (verifyPairedGETs); WB-23 then derives the HEAD's length and ETag from the GETs so compared.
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

// wtobWB55Observation permits B's expires_at in an R4 observation's own token rows.
func wtobWB55Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, table := range identifierTokenTables {
		wtobFxRowPaths(out, "WB-55", table, c.B.Tables[table], wtobWB55Image(table, nil, identifierTimeWindow{}))
	}
	return nil
}

// ---- WB-56: B' times authentication on /metrics ----

// wtobWB56Families is the histogram B' times each request's authentication in (authSecondsMetric,
// api/auth_series.go:31 at B ccd91893), labelled by the kind of credential it presented (:42-59).
var wtobWB56Families = []wtobFxMetricFamily{
	{name: "envoy_dispatch_auth_duration_seconds", histogram: true, labels: map[string]func(string) bool{
		"credential": wtobFxOneOf("cookie", "iap", "header", "personal_token", "broker_token", "shared_token", "service_token", "none"),
	}},
}

// wtobWB56Bounds are the histogram's bucket bounds as B' writes them (authSecondsBuckets,
// api/auth_series.go:36 at B ccd91893, with the +Inf bucket), sorted as text.
var wtobWB56Bounds = slices.Sorted(slices.Values([]string{"0.0025", "0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1", "+Inf"}))

func wtobWB56Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB56Observation takes B's authentication histogram out of a W-to-B comparison of a metrics
// scrape, where W's holds none of it, once it holds WB-40's histogram shape, its one label and
// exactly B's ten buckets for each credential.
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

// ---- WB-57: B' ties a broker-token session to its person ----

// wtobWB57Columns are the columns of a session_owners row, sorted
// (store/migrations/20261121130000_session_owners.up.sql at B ccd91893).
var wtobWB57Columns = []string{"first_at", "login", "session_id"}

// wtobWB57Rows judges B's session_owners rows of a window against proved, by session the person of
// each broker token of the window's requests that names one: each row is one TieSession inserted
// for such a session and its token's person, at most one for a pair, first_at inside B's window
// (recordSessionToken, api/broker_token.go:404,624-649; access.TieSession, access/store.go:706-723
// at B ccd91893), and W's window holds none, since nothing outside W's tests calls
// TieSession. It answers the keys of the rows to take out.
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

// wtobWB57Prove adds to proved the session of the broker token request presented, with the
// canonical login of the person it names; a token that names no person, or a results token, ties
// nothing (identifierBrokerTie).
func wtobWB57Prove(proved map[string]string, request identifierWToBRequest) {
	if tie := request.BrokerTie; tie.Session != "" && tie.Login != "" {
		proved[tie.Session] = tie.Login
	}
}

// wtobWB57Answer takes out of B's window the tie of the session the request's broker token proved
// to the token's person (wtobWB57Rows).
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

// wtobWB57Observation takes out of an R4 observation's own tables the ties of the sessions the
// broker tokens of its requests proved (wtobWB57Rows): each answer's request, as the case gives it
// and B's answer sent it.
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

// ---- WB-58: B' logs each scheduled architecture pass ----

// The two lines B's scheduled architecture pass logs on the importer's scheduled log
// (architecture/ticker.go:129-130,133 at B ccd91893), each with exactly its attributes, sorted, as
// the JSON handler writes them (cmd/dispatch/startup_github_loops.go:226).
const (
	wtobWB58Source   = "dispatch architecture: scheduled source"
	wtobWB58Finished = "dispatch architecture: scheduled pass finished"
)

var (
	wtobWB58SourceAttrs   = []string{"due", "github_requests", "level", "msg", "pass_at", "project", "repo", "time"}
	wtobWB58FinishedAttrs = []string{"level", "msg", "pass_at", "sources", "time"}
)

func wtobWB58Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB58Scheduled reports whether e is one of the two lines of a scheduled architecture pass.
func wtobWB58Scheduled(e r4LogEntry) bool {
	return e.Attrs["msg"] == wtobWB58Source || e.Attrs["msg"] == wtobWB58Finished
}

// wtobWB58Observation takes B's scheduled-pass lines out of each of an R4 observation's streams that
// holds one, wherever they stand, where W's stream holds none: each an INFO line with exactly its
// attributes, its pass_at not after the line's own time and inside the life of the process that
// logged it, from that process's first line of output to its read (the line's window,
// identifierSplitScheduledPasses), a source line's due a boolean and github_requests a
// non-negative integer, and each pass_at exactly one finished line, which a pass logs once
// (architecture/ticker.go:132-134 at B ccd91893), naming as sources the number of the stream's
// source lines of its pass_at. A pass starts before the lines its sync logs, so no line of the
// observation's own streams bounds it. Any other such line fails by name.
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

// ---- WB-59: B' appends step.recorded or plan.recorded for a step or plan write that sets a field ----

// wtobWB59Types is, by route, the event a write of it that sets a field of its record appends at
// B' (commitRecordWrite, api/steps.go:437,449-466 and api/plans.go:167 at B ccd91893;
// model.StepRecordedEventType and PlanRecordedEventType, model/model.go:4575-4576).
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

// wtobWB59Owners are the owner columns of an events row, null on a record event, which no issue,
// document or project owns (events/broker.go:409-412,435-440 at B ccd91893).
var wtobWB59Owners = []string{"issue_key", "artifact_id", "project_key"}

// wtobWB59Answer takes out of B's window the one record event a step or plan write B answered 2xx
// appends, and its one publish, which W's window lacks: an events row of the route's type with no
// owner, seq 0 (events/broker.go:234-235 at B ccd91893), notify false, since both types are quiet
// (:594,661-664), bound to the write's own transaction (wtobWB59Written), its actor the
// maker of the record's node where the window holds that node, and its payload B's answer record,
// write_recipients aside, beside changed, a non-empty list of the record's members
// (model.StepRecordedEventPayload, model/model.go:4591-4605); its publish is one copy on the record
// subject of its issue (contracts.DispatchRecordSubject; outbox/publisher.go:1992-1996), whose
// envelope carries the event with its issue, project and quiet set (wtobWB59Envelope), and whose
// stream message goes with it, B's stream head one past W's. A write that set no field appends
// none (api/steps.go:450-452), and nothing is taken out. The id in B's write_recipients is WB-1's:
// the refusal-build class predicts the event (identifierRefusalBuildKinds).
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

// wtobWB59Envelope holds the envelope of a record event's publish to the event the outbox carries
// on its record subject (envelope, outbox/publisher.go:1979-1987 at B ccd91893): its payload the
// event, of id and typ, naming the record's issue as issue_key and its project, which the row
// leaves null, and quiet true.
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

// wtobWB59Payload holds a record event's payload to B's answer: the answer's record, its
// write_recipients aside, beside changed, a non-empty list of members of that record.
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

// wtobWB59Written holds a record event to the write's own transaction and its actor to the record's
// maker. B's outbox records the event's publish in a statement of its own after the write commits,
// which writes the row again (recordBatch's update events, outbox/publisher.go:1058-1069 at B
// ccd91893), so the row's xmin is the write's only until then: an unpublished row's xmin is one of
// the workflow_nodes or workflow_tuples rows B's window wrote; a published row's is the outbox
// statement's, which every row of B's window holding it shares, each an events row whose publish it
// recorded, and no workflow row. Where the window holds the node of the record the request names,
// the event's actor is that node's maker (workflow_nodes.made_by, workflowstore/write.go:345-357 at
// B ccd91893) by kind and id.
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

// ---- WB-60: B' lists in its build announcement the events it emits ----

// wtobWB60Emits and wtobWB60Fields are the lists B's announcer writes in its own build's row
// (startup/started.go:251-254 at B ccd91893; model.RecordEventTypes, model/model.go:4583 at
// ccd91893; RecordEventFields, model/model.go:4664 at B d00d0711: handoff.recorded's waits_for,
// which 05bd599272 (#12195) adds).
var (
	wtobWB60Emits  = []any{model.StepRecordedEventType, model.PlanRecordedEventType}
	wtobWB60Fields = []any{"handoff.recorded:waits_for"}
)

// wtobWB60WTupleKinds and wtobWB60BTupleKinds are the tuple_kinds each build's announcer writes in
// its own build's row (startup/started.go:206-207 at W 6cece6d2, :253-254 at B ccd91893):
// refs.TupleKinds sorted (refs/backlink_counts.go:351-358 at both), the eight kinds it names
// (:353-354), storeArmPointers' changed_by_run and graphstore.PointerKinds' has_kind,
// triggered_by, constrained_by and prevented_by (refs/graph.go:324 at W, :367 at B;
// graphstore/reasoning.go:200-210 at both), storeArmPlacements' part_of (refs/graph.go:334 at W,
// :377 at B), and pmdoc.LinkKinds, the names of the block schema's block[] attributes
// (pmdoc/schema/blocks.json: needs, parent, serves and shaped at both, and attests at :136-142 at
// B, which 2ed241cca3 (#11524) adds).
var (
	wtobWB60WTupleKinds = []any{"anchored_to", "authored_by", "changed_by_run", "constrained_by", "decided_by", "followed_by", "from_ask",
		"has_kind", "in_document", "mentions", "needs", "owned_by", "parent", "part_of", "prevented_by", "serves", "shaped", "triggered_by"}
	wtobWB60BTupleKinds = []any{"anchored_to", "attests", "authored_by", "changed_by_run", "constrained_by", "decided_by", "followed_by",
		"from_ask", "has_kind", "in_document", "mentions", "needs", "owned_by", "parent", "part_of", "prevented_by", "serves", "shaped",
		"triggered_by"}
)

// wtobWB60Image permits in a pair of images of a server_build_announcements row B's lists
// (wtobWB60Lists) and each side's own build's tuple_kinds (wtobWB60TupleKinds).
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

// wtobWB60Lists takes emits and emits_fields out of B's image r, where W's image l lacks both, a
// column B's migration adds (store/migrations/20261222051742_server_build_announcements_emits.up.sql:33
// at B ccd91893): on a row of B's own build, own, exactly B's two lists; on a row of another build,
// null. The server.started payload's lists are each side's own row's, which the comparator binds
// (bindAnnouncement).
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

// wtobWB60TupleKinds takes tuple_kinds out of a pair of images whose lists differ where each is
// its own side's build's row, W's row of wOwn and B's of bOwn, and each lists exactly its build's
// kinds (wtobWB60WTupleKinds, wtobWB60BTupleKinds). A pair of rows of any other builds keeps its
// lists compared.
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

// wtobWB60Answer permits B's lists and each side's own tuple_kinds in the window's announcement
// rows (wtobWB60Image).
func wtobWB60Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	wOwn, bOwn := cmp.Or(c.W.BuildCommit, w.BuildCommit), cmp.Or(c.B.BuildCommit, b.BuildCommit)
	wtobFxRowPaths(out, "WB-60", "server_build_announcements", b.Tables["server_build_announcements"], wtobWB60Image(wOwn, bOwn))
	return nil
}

// wtobWB60Observation permits the same in an R4 observation's announcement rows, each side's own
// build being the first of its answers that names one.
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

// ---- WB-61: B' listener answers a stored registration with subagent_direct ----

// wtobWB61Pattern is the listener's registration route (packages/envoy/cmd/listener/api.go:5059 at
// B ccd91893).
const wtobWB61Pattern = "/v1/interests/subscribe"

// wtobWB61Answer takes subagent_direct out of B's 200 to a registration, where W's answer lacks it:
// B' answers every registration it stores with it, true (subscribeHandler,
// packages/envoy/cmd/listener/api.go:4585; listenerwire.SubscribeResponse,
// packages/envoy/listenerwire/listenerwire.go:784-791 at B ccd91893).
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

// ---- WB-62: B' project controller carries status_session ----

// wtobWB62Patterns are the controller routes (api/route_api_v{1,2}_projects_{key}_controller+put.go
// at B ccd91893).
var wtobWB62Patterns = []string{"/api/v1/projects/{key}/controller", "/api/v2/projects/{key}/controller"}

// wtobWB62Pair takes each member of pairs, [member, partner], out of B's object where W's lacks
// it: null or its partner's value, or, strict, its partner's value alone.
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

// wtobWB62Rows are the members B's project_controllers rows add beside W's, each with its partner
// (api/project_controller.go:265-281 at B ccd91893).
var wtobWB62Rows = [][2]string{{"status_session", "session"}, {"published_status_session", "published_session"}}

// wtobWB62Images adds WB-62's rules on B's project_controllers rows: an after image, a row the
// window wrote, holds each member at its partner's value, and any other image null or that value.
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

// wtobWB62Legacy judges at, a place of a project_controllers row W wrote before B's migration
// 20261221234500 ran, by the row as W left it (w) and as the migrated build holds it (h), each by
// place as JSON text: at must be one of WB-62's members, absent from W's row, holding its partner's
// value in h's row, as the migration adds both members to the rows that stand when it runs and
// copies session and published_session into them
// (store/migrations/20261221234500_project_controller_status_binding.up.sql:6-12 at B ccd91893).
// Any other place, or another value, fails naming the member alone.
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

// wtobWB62Names reports whether body names status_session, which takes it out of WB-62's state.
func wtobWB62Names(body []byte) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil {
		return false
	}
	_, named := members["status_session"]
	return named
}

// wtobWB62Answer permits, where the request names no status_session, B's controller answer's
// status_session at session's value or null, which B' takes from session (api/project_controller.go:22-27,
// 190-197 at B ccd91893), the same in the answer B's key stored (wtobWB62Stored), and B's window's
// project_controllers members (wtobWB62Images). A request that names it is wtobWB62Named's.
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

// wtobWB62Stored is a rule at an answer a controller write's key stored, {raw, json}: record judges
// its JSON and takes status_session out of B's, and the same member is cut from B's raw bytes, as
// settleRequestKey stores the answer the handler wrote (api/request_keys.go:1748-1784 at B ccd91893).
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

// wtobWB62Value takes each member of values out of B's object where W's lacks it, at exactly its
// value there.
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

// The refusals B' makes of a controller write that names status_session, which W reads as a write
// of session alone (api/project_controller.go:191-196,205-210 at B ccd91893).
const (
	wtobWB62InvalidText = "status_session must be a non-empty session ID or null"
	wtobWB62DaemonText  = "only this project's Legion daemon can publish a controller, with its own broker credential holding legion-status"
)

// wtobWB62Named judges a controller write W answered 200 whose body names status_session, which W
// has no member for and reads as a write of session alone (api/project_controller.go:98-143 at W),
// and which B' validates and stores (api/project_controller.go:184-236 at B ccd91893): a value with
// surrounding blanks, or blank, is B's 400 INVALID_PROJECT; a session or status_session that names a
// controller, from a writer that is not the project's daemon, is B's 403 ROLE_HOLDER_FORBIDDEN
// (wtobWB62Refusal); otherwise B stores the value, so its answer, the after image of the row its
// write wrote and the answer its key stored hold status_session, and that after image
// published_status_session too, at the body's value, where W's lack them. The harness sends a
// daemon's write with the daemon's own broker headers and no credential of its kinds
// (fieldRowBuildProjectController, credUnauthenticated); every other credential is a writer that is
// not the project's daemon.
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

// wtobWB62Refusal permits B's exact refusal, status with code and text, of a controller write W
// answered 200 with its record of a null session: the status, each answer's own Content-Length, the
// rows of the project's controller W's write wrote (taken out of W's window, where B's refusal wrote
// none), and the key's row, W's 200 against B's refusal kept, not committed, with no recovery point.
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

// wtobWB62KeyRow is the key's row of a controller write B refused: W's 200 kept, B's refusal kept,
// not committed, with no recovery point, its stored JSON and bytes the refusal.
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

// wtobWB62Observation permits B's project_controllers members in an R4 observation's own rows.
func wtobWB62Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	wtobWB62Images(out, c.B.Tables["project_controllers"])
	return nil
}

// ---- WB-63: B' records each document version's form ----

// wtobWB63Answer takes out B's artifact_version_forms rows, each held to its version
// (wtobFxArtifactVersionForms), where W's schema lacks the table.
func wtobWB63Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	return wtobFxBOnlyAnswer(c, out, "WB-63")
}

func wtobWB63Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxBOnlyObservation(c, out, "WB-63")
}

// ---- WB-64: B' declares its document replacement and repair counters at 0 ----

// wtobWB64Series are the two counters B' declares at 0 from start (Counter.Declare;
// api/unguarded_replacements.go:30,37,45-65 at B ccd91893), each with no label.
var wtobWB64Series = []string{"envoy_dispatch_document_replacements_unguarded_total", "envoy_dispatch_document_repairs_total"}

func wtobWB64Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB64Observation takes each of B's two declared counters out of a metrics scrape where W's
// scrape has no sample of it and B's reads 0, the declaration's value. Where W counted too, the two
// values compare; where W has none and B's is not 0, B counted, which fails naming WB-64.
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

// ---- WB-65: B' records a person-scoped session's close of another session's ask as the person ----

// wtobWB65Routes are the closes of an ask that askCloser decides the actor of (resolveAsk,
// api/ask_transitions.go:422-427; putAskStateV2's resolved and retracted, api/v2_asks.go:947-956 at
// B ccd91893).
var wtobWB65Routes = []identifierWToBRouteKey{{http.MethodPost, "/api/v1/asks/{id}/resolve"}, {http.MethodPut, "/api/v2/asks/{id}/state"}}

// wtobWB65Closes reports whether c is a close WB-65 names: a resolve, or a state write of resolved
// or retracted, sent with a credential that holds the person scope, a personal token or the
// broker's person token.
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

// wtobWB65Actor reports whether B's actor b stands for W's a as askCloser records the close of
// another session's ask (api/ask_transitions.go:442-455 at B ccd91893): W's the session the
// request acts as, B's the person, a user of the person's canonical login with that session in
// its act, trimmed (personWithAgent, api/asks.go:668-674; actSessionFromBody, api/server.go:3057).
// author, where the place shows it, is the ask's author, which must be another than that session.
// Equal actors are not WB-65's.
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

// wtobWB65At is the path rule that, at path in an object, puts W's actor in B's copy where B's
// stands for it (wtobWB65Actor): applies, where given, picks the objects it judges, and author
// reads the ask's author from one, where it holds it.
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

// wtobWB65Set is m with v at path, each object on the way copied.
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

// wtobWB65Stored is the path rule that puts W's resolution actor in B's stored answer of the close
// under the request's fresh key, its decoded JSON and its bytes, where B's actor stands for W's
// (wtobWB65At): the keyed layer stores the answer B sent, so it holds the same actor.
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

// wtobWB65StoredActor is rRaw, B's stored answer's bytes, with W's resolution.actor bytes from
// lRaw in place of B's, every other byte as B stored it.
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

// wtobWB65Refusal permits, on a close by a broker-issued token whose session parameter, trimmed,
// names another session than the one the token proved, B's refusal beside W's close, and reports
// whether the case is such a close B refused. askCloser reaches the person through
// personWithAgent, which first calls actingPerson (api/asks.go:668 at B ccd91893), and that refuses
// a credential acting for a session of its own whose session parameter names another, 403
// ACTOR_SESSION_MISMATCH (api/server.go:3009-3013), before any write; W closes the ask as the
// token's proven session (requireActor, api/ask_transitions.go:414 at W 6cece6d2). W's answer must
// be its close, with one ask.resolved acted by that session, whose rows, publishes and stream
// messages are taken out of W's side; B's side holds only its request's own key row with the 403
// it sent, beside the proof and introspection every broker request spends (WB-9c) and the session
// tie WB-57 judges. Anything else is an error naming it.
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

// wtobWB65Answer permits, on a close WB-65 names, B's record of the person where W records the
// session, at each place the close writes its actor: the answer's resolution and its copy stored
// under a fresh key (wtobWB65Stored), the ask row's resolution (docs.AskResolution,
// docs/ask_row.go:136-157 at B ccd91893), the ask node's tuples' who (asks.Resolved's Who,
// :137-138), and the ask.resolved event with what its actor's kind decides (wtobWB65Event); or,
// where B refuses a broker token's close whose session parameter names another session, that
// refusal (wtobWB65Refusal). Any other actor, an own ask's close, or a credential without the
// person scope stays a difference.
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

// wtobWB65Resolved is each ask.resolved row d's window added.
func wtobWB65Resolved(d *identifierRequestEffectDelta) []r4TableRow {
	return slices.DeleteFunc(wtobFxAdded(d, "events"), func(row r4TableRow) bool { return wtobFxImage(row, "after")["type"] != "ask.resolved" })
}

// wtobWB65Event holds the close's ask.resolved, one on each side, where B's actor stands for W's
// (wtobWB65Actor), to what the actor's kind decides at B ccd91893: B's event notifies and W's does
// not (events/broker.go:671); each subject B's event reaches beyond W's but its project-keyed one,
// which WB-10a takes out (wtobWB10aAnswer), is a routed copy of a notifying event
// (outbox/publisher.go:1355-1368), a copy of B's owner publish taken out of B's side with its
// stream message; W's envelope carries the session as source_session and B's none (:2021-2022);
// and where W's window adds the issue's issue_sessions row of the session, whose trigger takes a
// session actor's event alone (store/migrations/20261204124951_events_issue_sessions.up.sql:75-84,
// 130-131), it is exactly that row, at W's event's created_at, taken out of W's side, and B's
// window adds none. The event's and its envelope's actor, notify and payload.resolution.actor then
// compare as W's, and its published_destinations as W's once the routed copies' subjects and,
// through WB-10a, the project-keyed one are out.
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

// wtobWB65AsW is B's ask.resolved text with W's actor, notify and payload.resolution.actor, every
// other byte as B wrote it.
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

// ---- WB-66: B's access line names the caller of a request for an ask its handler refuses ----

// wtobWB66Prefixes are the routes whose path {id} is an ask's, each with the routes below it: B's
// seen-target layer holds them (seenTargetOf, api/seen_target.go:149-157 at B ccd91893) and runs
// optionalActor, which notes the caller on the access line, before any other layer (withinSeenTarget,
// :41-72, the call at :48; its place outside every other layer, api/server.go:1550).
var wtobWB66Prefixes = []string{"/api/v1/asks/{id}", "/api/v2/asks/{id}"}

// wtobWB66Callers is, by credential, the caller_kind and caller an access line names for a request
// that credential sent once its caller is noted (accesslog.Note): the person cookie's user and its
// login.
var wtobWB66Callers = map[identifierCredentialKind][2]string{credPersonCookie: {"user", wtobFxPersonLogin}}

func wtobWB66Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB66Observation permits, on the access line of a request to a route whose path id is an ask,
// which both builds refuse with the same 4xx, W's anonymous caller where B names the caller the
// request's own credential names: W notes no caller before its handler refuses the id
// (changeAskFollower, api/ask_followers.go:103-121 at W), and B's seen-target layer notes it first.
// Any other caller on either side, another status or a status pair that differs fails by name.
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

// ---- WB-69: B' names each request's start on its access line where test hooks are on ----

// wtobWB69Observation takes out the request_started_at B's access line carries where Dispatch's
// test hooks are on (identifierAccessRequestStartedAt; RecordRequestStart and
// fieldRequestStartedAt, accesslog/accesslog.go:502,1284,1416-1418 at B ccd91893; e97e81d06b,
// #11900) from each access line of every log stream whose W line, at the same place, lacks it, as
// WB-25 takes out github_calls. B's value must be an RFC 3339 time inside B's window of its line.
// W writes no such attribute, so an access line of W's that carries it fails by name.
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

// ---- WB-70: B's handoffs carry step_session ----

// wtobWB70Routes are the handoff writes, the routes of recordHandoffInput (api/handoffs.go:90 at B
// ccd91893).
var wtobWB70Routes = []identifierWToBRouteKey{{http.MethodPost, "/api/v1/issues/{key}/handoffs/{phase}"}, {http.MethodPost, "/api/v2/issues/{key}/handoffs"}}

// wtobWB70Answer permits, on a handoff write whose body names no step_session, B's
// handoffs.step_session where W's image lacks it (W's insert has no such column,
// api/handoffs.go:136 at W 6cece6d2). Migration 20261217042125_handoffs_step_session.up.sql adds it
// nullable with no default (:28 at B ccd91893), and recordHandoff inserts what handoffStepSession
// answers, nil where the body names none (api/handoffs.go:146-149,191-194), so the member must be
// null (wtobWB70Row).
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

// wtobWB70Row takes step_session out of each image of B's handoffs row whose paired W image lacks
// it, where B's value is null; a value, or the member on W, is an error.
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

// ---- WB-79: B' names the session an unkeyed shared-token claim release named ----

// wtobWB79Pattern is the release WB-79 states: the /api/v1 route, which keeps a DELETE unkeyed
// (keyedMethod, api/request_keys.go:349 at W 6cece6d2).
const wtobWB79Pattern = "/api/v1/issues/{key}/claim"

func wtobWB79Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB79Observation permits, on the one access line of an unkeyed release the shared agent token
// sent (DELETE /api/v1/issues/{key}/claim), W's shared-token caller with no caller id and no
// credential where B's line names the session the request's body named, with credential
// shared-token. Both builds note that session (bearerSessionActor, api/server.go:1868 at W, :2424 at
// B ccd91893). W's release then reads the person scope through a second resolution
// (callerHoldsScope, api/issue_claim.go:866 and api/server.go:2478-2484 at W), whose note of the
// shared token (:1632) replaces the session's; B's sight gate carries the caller it resolved
// (holdToSight, api/server.go:1527 and api/sight.go:446-449,504-506 at B; af0b5cf35a, #9626), so
// no later resolution notes anything. Another caller on either side, a keyed release, another
// credential and two bodies fail by name; another route is not the entry's.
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
