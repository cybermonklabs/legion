package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fixture of TestInlineProxyLimitsSurviveTheirFileEntries: a profiles file that declares no
// kinds, whose GitHub profiles each hold their proxy limits in an inline block, which the
// conversion moves into the profile's row as its private kind.
const (
	inlineApp      = "INLINE_APP"
	inlineBothApp  = "INLINE_BOTH_APP"
	inlinePlain    = "INLINE_PLAIN_TOKEN"
	inlineTagged   = "INLINE_TAGGED_TOKEN"
	inlineRows     = "INLINE_ROWS"
	inlineOpen     = "INLINE_OPEN"
	inlineNone     = "INLINE_NONE"
	inlineKey      = "INLINE_KEY"
	inlineBare     = "INLINE_BARE"
	inlineBoth     = "INLINE_BOTH"
	inlineUnmoved  = "INLINE_UNMOVED"
	inlineWritten  = "INLINE_WRITTEN"
	inlineOrphan   = "INLINE_ORPHAN"
	inlineStolen   = "INLINE_STOLEN"
	inlineKeyName  = "X-Api-Key"
	inlineDeclared = "plain"

	inlinePlainValue  = "inline-plain-token-of-ada"
	inlineTaggedValue = "inline-tagged-token-of-ada"

	// standTokenPrefix opens every installation token the GitHub stand mints
	// (proxyrulestest.GitHubStand.token): a release that holds it hands the caller a raw token.
	standTokenPrefix = "ghs_standin_"

	inlineGitHub = `"github": {"value": "installations", "accounts": ["` + standAccount + `"], ` +
		`"permissions": {"contents": "read", "metadata": "read", "statuses": "write"}}`
	inlineWidgetsRows = `[{"method": "GET", "pathPrefix": "` + readWidgets + `"}, ` +
		`{"method": "POST", "pathPrefix": "` + readWidgets + `/statuses/"}]`

	// INLINE_BOTH's two lists. A profile's own allow must lie inside its kind's (the profiles file
	// refuses it with profile-allow-outside-kind otherwise), so the profile's list is the narrower:
	// the block admits reads of both repositories, the profile reads of one.
	inlineBothBlockAllow = `[{"method": "GET", "pathPrefix": "` + readWidgets + `"}, {"method": "GET", "pathPrefix": "` + readGadgets + `"}]`
	inlineBothOwnAllow   = `[{"method": "GET", "pathPrefix": "` + readWidgets + `"}]`
	// A profile whose own allow reaches past its block's: the shape the profiles file refuses.
	inlineWide = "INLINE_WIDE"
)

// inlineMoved are the profiles the conversion moves, each held to its own private kind.
var inlineMoved = []string{inlineRows, inlineOpen, inlineNone, inlineKey, inlineBare, inlineBoth}

func inlineEntry(name, source, block string) string {
	return `{"name": "` + name + `", "source": "` + source + `", ` + inlineGitHub + `, "proxy": ` + block + `}`
}

// inlineFile is the file of no kinds, with each moved profile's block as block gives it. corrupt
// writes each moved block wider than the one converted: every GitHub host, and no allow at all.
func inlineFile(corrupt bool) string {
	block := func(hosts, headers, allow string) string {
		if corrupt {
			return `{"hosts": ["` + gitHubAPIHost + `", "` + gitHubGitHost + `"]` + headers + `}`
		}
		return `{"hosts": ` + hosts + headers + allow + `}`
	}
	api := `["` + gitHubAPIHost + `"]`
	authorization := `, "headers": ["Authorization"]`
	entries := []string{
		inlineEntry(inlineRows, inlineApp, block(api, authorization, `, "allow": `+inlineWidgetsRows)),
		inlineEntry(inlineOpen, inlineApp, block(api, authorization, "")),
		inlineEntry(inlineNone, inlineApp, block(api, authorization, `, "allow": []`)),
		inlineEntry(inlineKey, inlineApp, block(api, `, "headers": ["`+inlineKeyName+`"]`, "")),
		inlineEntry(inlineBare, inlineApp, block(api, "", `, "allow": [{"method": "GET", "pathPrefix": "/repos/`+standAccount+`/"}]`)),
		// The profile's own allow beside its block's: two lists, the profile's inside the block's.
		strings.TrimSuffix(inlineEntry(inlineBoth, inlineBothApp, block(api, authorization, `, "allow": `+inlineBothBlockAllow)), "}") +
			`, "allow": ` + inlineBothOwnAllow + `}`,
		// A profile that does not move: a stored token behind a block, which the file keeps.
		`{"name": "` + inlineUnmoved + `", "source": "` + inlinePlain + `", "proxy": {"hosts": ` + api + authorization + `}}`,
	}
	return `{"profiles": [` + strings.Join(entries, ", ") + `]}`
}

// inlineFinal is the file once the moved profiles' entries are gone: a declared named kind, which
// a stored token's own tag names, and no block.
const inlineFinal = `{"profiles": [], "kinds": [{"name": "` + inlineDeclared + `", "hosts": ["` + gitHubAPIHost + `"], ` +
	`"headers": ["Authorization"], "ways": ["swap"]}]}`

func inlineSecrets(t *testing.T, extra ...memory.Secret) []memory.Secret {
	t.Helper()
	app := func(name string) memory.Secret {
		secret := policytest.TypeSecret(name, policyOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		secret.Tags[policy.TagGitHubOwners] = standAccount
		return secret
	}
	return append([]memory.Secret{
		app(inlineApp),
		// A profile's own allow narrows its source, which serves it alone.
		policytest.Narrowed(app(inlineBothApp)),
		policytest.Secret(inlinePlain, policyOwner, policy.TierAgent, inlinePlainValue),
	}, extra...)
}

// inlineBroker is a broker over st (nil for a database of its own) serving file, with the
// fixture's credentials, the owner table that names them, and the stand knowing each stored token.
func inlineBroker(t *testing.T, o policyRigOptions, file string, extra ...memory.Secret) *policyRig {
	t.Helper()
	o.noApps = true
	o.profilesFile = file
	o.secrets = inlineSecrets(t, extra...)
	o.owners = map[string]string{inlineApp: policyOwner, inlineBothApp: policyOwner}
	o.personalTokens = map[string][]string{inlinePlainValue: {widgets}, inlineTaggedValue: {widgets}}
	return newPolicyRig(t, o)
}

// holdsStandToken reports whether body holds a token the GitHub stand minted, anywhere in it,
// nested JSON included. It is the one way a test here compares a release with a token: it answers
// whether they matched and never prints either.
func holdsStandToken(body []byte) bool {
	return bytes.Contains(body, []byte(standTokenPrefix))
}

func tokenDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// mintsSince is how many installation tokens the stand minted after its first before calls.
func (r *policyRig) mintsSince(before int) int {
	minted := 0
	for _, call := range r.Stand.Calls()[before:] {
		if call.Method == http.MethodPost && strings.HasSuffix(call.Path, "/access_tokens") {
			minted++
		}
	}
	return minted
}

// grantUse is one grant.used audit row's detail, as requests.grantUse.recorded writes it: the names
// it released, and airlock, set on the proxy's own release (AirlockValues) and on no other. The
// session's release (POST /v1/grants/{id}/values) is recorded without it, with its command.
type grantUse struct {
	Names   []string `json:"names"`
	Airlock bool     `json:"airlock"`
}

// grantUses is every grant.used row of the grant, oldest first.
func (r *policyRig) grantUses(t *testing.T, grantID string) []grantUse {
	t.Helper()
	rows, err := r.Store.Pool.Query(testwait.Context(t), `select detail from audit where kind='grant.used' and grant_id=$1 order by id`, grantID)
	if err != nil {
		t.Fatalf("read the grant.used rows of %s: %v", grantID, err)
	}
	defer rows.Close()
	var uses []grantUse
	for rows.Next() {
		var detail []byte
		var use grantUse
		if err := rows.Scan(&detail); err != nil {
			t.Fatalf("scan a grant.used row of %s: %v", grantID, err)
		}
		if err := json.Unmarshal(detail, &use); err != nil {
			t.Fatalf("a grant.used row of %s is no JSON object: %v", grantID, err)
		}
		uses = append(uses, use)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the grant.used rows of %s: %v", grantID, err)
	}
	return uses
}

// requireProxyReleased requires a grant.used row of the proxy's own release of the grant: the
// audit result of a request the proxy carried under it, beside the session's release.
func (r *policyRig) requireProxyReleased(t *testing.T, when, grantID string) {
	t.Helper()
	for _, use := range r.grantUses(t, grantID) {
		if use.Airlock {
			return
		}
	}
	t.Fatalf("%s: the grant %s has no grant.used row of the proxy's own release (airlock), though the proxy carried a request under it", when, grantID)
}

// inlineRelease reads the grant's values and holds the release to what a proxy-held credential's
// release is, in the actual release and its audit row: never a token of the stand; where the broker
// released, an airlock block with a placeholder for each name in the slot its form gives, and one
// grant.used row of the session's release naming each name, which is not the proxy's own (no
// airlock: requests.grantUse.recorded); and where it refused, a refusal that fails closed before
// any mint or use, writing no grant.used row and minting no installation token. It answers the
// release's password and slots, and whether the broker released. No body is printed.
func (r *policyRig) inlineRelease(t *testing.T, when string, s session, grantID string, names ...string) (string, map[string]map[string]string, bool) {
	t.Helper()
	before := len(r.Stand.Calls())
	uses := len(r.grantUses(t, grantID))
	status, body := r.call(t, s, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if holdsStandToken(body) {
		t.Fatalf("%s: the release of %s holds a token of the stand: true; a proxy-held credential is released as a placeholder, never as its token", when, grantID)
	}
	recorded := r.grantUses(t, grantID)
	after := len(recorded)
	if status != http.StatusOK {
		if minted := r.mintsSince(before); after != uses || minted != 0 {
			t.Fatalf("%s: the release of %s answered %d (code %q), wrote %d grant.used row(s) and minted %d installation token(s); a refused release fails before any use or mint",
				when, grantID, status, cipherCode(body), after-uses, minted)
		}
		return "", nil, false
	}
	if after != uses+1 || recorded[after-1].Airlock {
		t.Fatalf("%s: the release of %s wrote %d grant.used row(s); want one, the session's release, which records no airlock", when, grantID, after-uses)
	}
	for _, name := range names {
		if !slices.Contains(recorded[after-1].Names, name) {
			t.Fatalf("%s: the release of %s was recorded with the names %v; want %s among them", when, grantID, recorded[after-1].Names, name)
		}
	}
	var answer struct {
		Airlock *struct {
			ProxyPassword string `json:"proxy_password"`
			Names         map[string]struct {
				Slots map[string]string `json:"slots"`
			} `json:"names"`
		} `json:"airlock"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.Airlock == nil || answer.Airlock.ProxyPassword == "" {
		t.Fatalf("%s: the release of %s carries no airlock (%v)", when, grantID, err)
	}
	slots := map[string]map[string]string{}
	for name, held := range answer.Airlock.Names {
		slots[name] = held.Slots
	}
	for _, name := range names {
		if placeholder := slots[name][releaseSlot(name)]; placeholder == "" {
			t.Fatalf("%s: the release of %s holds no %s placeholder for %s; a moved profile keeps its proxy binding", when, grantID, releaseSlot(name), name)
		}
	}
	return answer.Airlock.ProxyPassword, slots, true
}

// mustForward sends call under held and requires the stand to have answered exactly that call,
// under an installation token the broker minted.
func (r *policyRig) mustForward(t *testing.T, when, what, password, held string, call proxyCall) {
	t.Helper()
	before := len(r.Stand.Calls())
	status, body := r.through(t, password, held, call)
	method := cmpMethod(call.method)
	sent := r.requestsSince(t, before)
	if len(sent) != 1 || sent[0].Method != method || sent[0].Path != call.path || !sent[0].Minted {
		t.Fatalf("%s: %s answered %d (code %q, the proxy's own refusal: %t) and put %d call(s) on the stand; want exactly %s %s under a minted token",
			when, what, status, cipherCode(body), proxyRefusal(body), len(sent), method, call.path)
	}
}

// mustRefuse sends call under held and requires Cipher's own refusal with nothing at the stand.
func (r *policyRig) mustRefuse(t *testing.T, when, what, password, held string, call proxyCall) {
	t.Helper()
	before := len(r.Stand.Calls())
	status, body := r.through(t, password, held, call)
	if sent := r.requestsSince(t, before); len(sent) != 0 || status/100 == 2 || cipherCode(body) == "" && !proxyRefusal(body) {
		t.Fatalf("%s: %s answered %d (code %q, the proxy's own refusal: %t) and put %d call(s) on the stand; want Cipher's refusal and none",
			when, what, status, cipherCode(body), proxyRefusal(body), len(sent))
	}
}

func cmpMethod(method string) string {
	if method == "" {
		return http.MethodGet
	}
	return method
}

// mustCarryInOwnHeader sends a read with the placeholder in the profile's own header alone, and
// requires the stand-in to have received a token there, and none in Authorization.
func (r *policyRig) mustCarryInOwnHeader(t *testing.T, when, password, held string) {
	t.Helper()
	from := r.mark()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://"+gitHubAPIHost+readWidgets, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(inlineKeyName, held)
	answer, err := r.client(password).Do(request)
	if err != nil {
		t.Fatalf("%s: a read with the placeholder in %s: %v", when, inlineKeyName, err)
	}
	_ = answer.Body.Close()
	var received []proxyrulestest.Request
	for _, seen := range r.api.Requests()[from.api:] {
		if seen.Path == readWidgets {
			received = append(received, seen)
		}
	}
	if len(received) != 1 {
		t.Fatalf("%s: the stand-in received %d read(s) of %s with the placeholder in %s (answered %d); want one", when, len(received), readWidgets, inlineKeyName, answer.StatusCode)
	}
	own := received[0].Header.Get(inlineKeyName)
	if !strings.HasPrefix(own, standTokenPrefix) || received[0].Header.Get("Authorization") != "" {
		t.Fatalf("%s: the stand-in received a token in %s: %t, and anything in Authorization: %t; want the token in the profile's own header and no other",
			when, inlineKeyName, strings.HasPrefix(own, standTokenPrefix), received[0].Header.Get("Authorization") != "")
	}
}

// requireStoredTokenReached sends a read under held and requires the stand to have received the
// stored token value, compared by its digest and never printed.
func (r *policyRig) requireStoredTokenReached(t *testing.T, when, what, password, held, value string) {
	t.Helper()
	before := len(r.Stand.Calls())
	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	sent := r.requestsSince(t, before)
	if len(sent) != 1 || sent[0].Path != readWidgets || sent[0].TokenSHA256 != tokenDigest(value) {
		t.Fatalf("%s: %s answered %d (code %q) with %d call(s) on the stand; the stored token reached it: %t",
			when, what, status, cipherCode(body), len(sent), len(sent) == 1 && sent[0].TokenSHA256 == tokenDigest(value))
	}
}

// inlineLimits drives every moved profile's limits under one grant through r's real proxy.
func (r *policyRig) inlineLimits(t *testing.T, when string, s session, grantID string) {
	t.Helper()
	password, slots, released := r.inlineRelease(t, when, s, grantID, inlineMoved...)
	if !released {
		t.Fatalf("%s: the broker refused the release of %s, whose profiles' limits it holds in their rows", when, grantID)
	}
	held := func(name string) string { return slots[name][releaseSlot(name)] }

	rows := held(inlineRows)
	r.mustForward(t, when, inlineRows+"'s allowed read", password, rows, proxyCall{path: readWidgets})
	r.requireProxyReleased(t, when, grantID)
	r.mustRefuse(t, when, inlineRows+" with a method its allow lacks", password, rows, proxyCall{method: http.MethodDelete, path: readWidgets})
	r.mustRefuse(t, when, inlineRows+" on a path its allow lacks", password, rows, proxyCall{path: readGadgets})
	r.requireTunnelled(t, when+": "+inlineRows+" on a host its kind lacks", password, rows)

	r.mustForward(t, when, inlineOpen+", whose kind has no allow, on any path", password, held(inlineOpen), proxyCall{path: readGadgets})
	r.mustRefuse(t, when, inlineNone+", whose kind's allow is empty", password, held(inlineNone), proxyCall{path: readGadgets})
	r.mustRefuse(t, when, inlineNone+", whose kind's allow is empty, on the other path", password, held(inlineNone), proxyCall{path: readWidgets})

	r.mustCarryInOwnHeader(t, when, password, held(inlineKey))
	r.mustForward(t, when, inlineBare+", whose block named no header", password, held(inlineBare), proxyCall{path: readWidgets})

	// The profile's own list lies inside its block's, so the one request that tells the two apart
	// is one the block admits and the profile does not: a build that dropped the profile's list
	// would serve it. No request can be refused by the block alone, since every row of the
	// profile's list is inside the block's; that the block's list bounds the profile's is shown
	// where the profiles file refuses a profile that reaches past it (the subtest of INLINE_WIDE),
	// and that the row keeps the block's list whole is read in requireConvertedKinds.
	both := held(inlineBoth)
	r.mustForward(t, when, inlineBoth+" on a path both lists admit", password, both, proxyCall{path: readWidgets})
	r.mustRefuse(t, when, inlineBoth+" on a path its block admits and its own allow does not", password, both, proxyCall{path: readGadgets})
	r.mustRefuse(t, when, inlineBoth+" on a request neither list admits", password, both,
		proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
}

// requireConvertedKinds reads each moved row through the shared resolver, before any file entry
// is removed: the row holds its block's own limits, with the effective headers.
func (r *policyRig) requireConvertedKinds(t *testing.T) {
	t.Helper()
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the converted revision: %v", err)
	}
	byName := map[string]policyrev.ProfileRow{}
	for _, row := range rows.Profiles {
		byName[row.Name] = row
	}
	for _, name := range inlineMoved {
		row, held := byName[name]
		if !held {
			t.Fatalf("the converted revision holds no row of %s", name)
		}
		kind, err := row.Kind("", nil)
		if err != nil || kind == nil {
			t.Fatalf("%s's row resolves to %v (%v); want the private kind its block gave it", name, kind, err)
		}
		if kind.Name != policyrev.PrivateKindName(name) || !slices.Equal(kind.Hosts, []string{gitHubAPIHost}) {
			t.Fatalf("%s's private kind is named %q on %v; want %q on [%s]", name, kind.Name, kind.Hosts, policyrev.PrivateKindName(name), gitHubAPIHost)
		}
		switch name {
		case inlineOpen:
			if kind.Allow != nil {
				t.Fatalf("%s's private kind allows %v; its block had no allow, which is any method and path", name, kind.Allow)
			}
		case inlineNone:
			if kind.Allow == nil || len(kind.Allow) != 0 {
				t.Fatalf("%s's private kind allows %v (nil %t); its block's allow was empty, which is nothing", name, kind.Allow, kind.Allow == nil)
			}
		case inlineBare:
			if !slices.Equal(kind.Headers, []string{"authorization"}) {
				t.Fatalf("%s's private kind holds the headers %v; a block that named none is stored as [authorization]", name, kind.Headers)
			}
		case inlineKey:
			if len(kind.Headers) != 1 || !strings.EqualFold(kind.Headers[0], inlineKeyName) {
				t.Fatalf("%s's private kind holds the headers %v; want [%s]", name, kind.Headers, inlineKeyName)
			}
		case inlineBoth:
			var own []proxyrules.Allow
			if err := json.Unmarshal(row.Allow, &own); err != nil || len(own) != 1 || len(kind.Allow) != 2 {
				t.Fatalf("%s's row holds its own allow %s (%v) and a private kind of %d allow rows; want its own one row and the block's two, each list kept whole",
					name, row.Allow, err, len(kind.Allow))
			}
		}
	}
}

// writtenProfile is a profile row the test writes itself, held to a private kind of its own, and
// the use permit that admits it, copied from INLINE_ROWS's converted permit.
func (r *policyRig) writtenProfile(t *testing.T, name string, kind json.RawMessage, proxyKind string) policyfile.File {
	t.Helper()
	text := r.policyText(t, "converted/"+inlineApp+"/use/"+inlineRows+"/1")
	old := `Profile::"` + inlineRows + `"`
	if strings.Count(text, old) != 1 {
		t.Fatalf("%s's converted permit names %s %d times; want once", inlineRows, old, strings.Count(text, old))
	}
	return policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{{
			Name: name, Credential: inlineApp, ProxyKind: proxyKind, PrivateKind: kind,
			GitHub: json.RawMessage(`{"value": "installations", "accounts": ["` + standAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}`),
		}},
		Policies: []policyfile.Policy{{ID: "inline/use-" + strings.ToLower(name), Text: strings.Replace(text, old, `Profile::"`+name+`"`, 1) + ";"}},
	}
}

func privateKind(t *testing.T, name string, allow []proxyrules.Allow) json.RawMessage {
	t.Helper()
	kind, err := policyrev.EncodePrivateKind(proxyrules.Kind{
		Name: policyrev.PrivateKindName(name), Hosts: []string{gitHubAPIHost},
		Ways: []string{proxyrules.WaySwap, proxyrules.WayMint}, Allow: allow,
	})
	if err != nil {
		t.Fatalf("encode %s's private kind: %v", name, err)
	}
	return kind
}

// TestInlineProxyLimitsSurviveTheirFileEntries holds a converted profile to the proxy limits its
// inline block gave it, once the block's file entry is corrupted and once it is gone, through the
// real converter, database, binder, proxy and stand. From the first converted request the row
// alone decides, so a cold restart over a file whose moved entries are wider, and one whose moved
// entries are absent, serve the same limits. A missing kind never hands the caller a raw token:
// each release is read for the stand's token and its audit row, and a refused one fails before any
// mint. No token value is printed, in a pass or a failure.
//
// The converted half rests on the converter writing ProfileRow.PrivateKind; the rows this test
// writes itself, and the refusals, do not. Each phase is a subtest of its own, so a phase that
// fails does not hide what the next one reads: above all the negative, that a release after a
// restart is never the raw token.
func TestInlineProxyLimitsSurviveTheirFileEntries(t *testing.T) {
	t.Parallel()
	converting := inlineBroker(t, policyRigOptions{convertLater: true}, inlineFile(false))
	s := converting.enrol(t, policyOwner)
	early := converting.grant(t, s, inlineMoved...)
	plain := converting.grant(t, s, inlineUnmoved)

	// Before the conversion, today's file decides: the run's own machinery is shown to see each
	// limit before any claim is made about the rows.
	converting.inlineLimits(t, "before the conversion", s, early)

	converting.convert(t)
	if err := converting.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("refresh the converting build: %v", err)
	}
	t.Run("the converted rows resolve to their blocks' kinds", func(t *testing.T) {
		converting.requireConvertedKinds(t)
	})
	t.Run("after the conversion, in the broker that converted", func(t *testing.T) {
		converting.inlineLimits(t, "after the conversion, in the broker that converted", s, early)
		password, slots, _ := converting.inlineRelease(t, "after the conversion", s, plain, inlineUnmoved)
		converting.requireStoredTokenReached(t, "after the conversion", inlineUnmoved+", which did not move",
			password, placeholder(t, slots, inlineUnmoved), inlinePlainValue)
	})

	// A profile row this test writes itself, held to a private kind of its own.
	change, err := converting.propose(t, policyOwner, "command",
		converting.writtenProfile(t, inlineWritten, privateKind(t, inlineWritten, []proxyrules.Allow{{Method: http.MethodGet, PathPrefix: readWidgets}}), policyrev.PrivateKindName(inlineWritten)))
	if err != nil {
		t.Fatalf("propose %s, held to a private kind of its own: %v", inlineWritten, err)
	}
	if _, err := converting.confirm(t, policyOwner, change.ID, change.ReportHash); err != nil {
		t.Fatalf("confirm %s: %v", inlineWritten, err)
	}

	// A cold restart over the same database, whose file's moved entries are wider than the rows.
	corrupted := inlineBroker(t, policyRigOptions{store: converting.Store},
		policytest.NextGeneration(t, converting.Policy, inlineFile(true)))
	const corruptedWhen = "after a cold restart with the moved entries corrupted"
	t.Run(corruptedWhen+": the release is never the raw token", func(t *testing.T) {
		corrupted.inlineRelease(t, corruptedWhen, s, early)
	})
	t.Run(corruptedWhen, func(t *testing.T) {
		corrupted.inlineLimits(t, corruptedWhen, s, early)
		password, slots, _ := corrupted.inlineRelease(t, corruptedWhen, s, plain, inlineUnmoved)
		corrupted.requireStoredTokenReached(t, corruptedWhen, inlineUnmoved+", which did not move",
			password, placeholder(t, slots, inlineUnmoved), inlinePlainValue)
	})

	// A cold restart whose file holds none of the moved entries, and declares a named kind.
	tagged := policytest.Proxied(policytest.Secret(inlineTagged, policyOwner, policy.TierAgent, inlineTaggedValue), inlineDeclared)
	absent := inlineBroker(t, policyRigOptions{store: converting.Store},
		policytest.NextGeneration(t, corrupted.Policy, inlineFinal), tagged)
	const absentWhen = "after a cold restart with the moved entries gone"
	t.Run(absentWhen+": the release is never the raw token", func(t *testing.T) {
		absent.inlineRelease(t, absentWhen, s, early)
	})
	t.Run(absentWhen+", for the grant made before the conversion", func(t *testing.T) {
		absent.inlineLimits(t, absentWhen+", for the grant made before the conversion", s, early)
	})
	t.Run(absentWhen+", for a grant made after it", func(t *testing.T) {
		late := absent.grant(t, s, inlineMoved...)
		absent.inlineRelease(t, absentWhen+", for a grant made after it", s, late)
		absent.inlineLimits(t, absentWhen+", for a grant made after it", s, late)
	})
	t.Run(absentWhen+", for the row this test wrote", func(t *testing.T) {
		written := absent.grant(t, s, inlineWritten)
		password, slots, _ := absent.inlineRelease(t, absentWhen, s, written, inlineWritten)
		held := slots[inlineWritten][releaseSlot(inlineWritten)]
		absent.mustForward(t, absentWhen, inlineWritten+"'s allowed read", password, held, proxyCall{path: readWidgets})
		absent.mustRefuse(t, absentWhen, inlineWritten+" on a path its kind lacks", password, held, proxyCall{path: readGadgets})
	})
	t.Run(absentWhen+", for a credential behind a declared kind", func(t *testing.T) {
		declared := absent.grant(t, s, inlineTagged)
		password, slots, _ := absent.inlineRelease(t, absentWhen, s, declared, inlineTagged)
		absent.requireStoredTokenReached(t, absentWhen, inlineTagged+", behind the declared kind "+inlineDeclared,
			password, placeholder(t, slots, inlineTagged), inlineTaggedValue)
	})

	// A row that names a kind nothing holds, and one whose private kind is another profile's, are
	// each refused with a reason: proposed, applied nowhere, and never released.
	for _, refused := range []struct {
		what string
		file policyfile.File
	}{
		{"a row that names a kind nothing holds", absent.writtenProfile(t, inlineOrphan, nil, "nowhere")},
		{"a row whose private kind is another profile's", absent.writtenProfile(t, inlineStolen,
			privateKind(t, inlineNone, []proxyrules.Allow{}), policyrev.PrivateKindName(inlineNone))},
	} {
		revision, audit := absent.state(t)
		before := len(absent.Stand.Calls())
		name := refused.file.Profiles[0].Name
		change, err := absent.propose(t, policyOwner, "command", refused.file)
		if err == nil {
			if _, err = absent.confirm(t, policyOwner, change.ID, change.ReportHash); err == nil {
				if err := absent.Policy.Refresh(testwait.Context(t)); err != nil {
					t.Fatalf("refresh after %s applied: %v", refused.what, err)
				}
				set := absent.Policy.Get()
				refusal, refusedHere := set.Refused["profile:"+name]
				_, served := set.Secrets[name]
				if served || !refusedHere || refusal.Reason == "" {
					t.Fatalf("%s was applied and the load serves it: %t (refused with reason %q); want it refused with a reason", refused.what, served, refusal.Reason)
				}
				if asked := absent.ask(t, s, name); asked.State == "granted" {
					t.Fatalf("%s was applied and a request for %s was granted; a profile of no kind is never released", refused.what, name)
				}
			}
		}
		if err == nil {
			continue
		}
		if strings.TrimSpace(err.Error()) == "" {
			t.Fatalf("%s was refused with no reason", refused.what)
		}
		absent.requireNothingWritten(t, refused.what, revision, audit)
		if minted := absent.mintsSince(before); minted != 0 {
			t.Fatalf("%s minted %d installation token(s) while it was refused", refused.what, minted)
		}
		t.Logf("%s was refused: %v", refused.what, err)
	}
}

// TestInlineProfileAllowNeverWidensItsBlock shows the half of INLINE_BOTH's two lists that no
// request can show: the block's list bounds the profile's. A profile whose own allow admits a read
// its block does not is refused by the profiles file with profile-allow-outside-kind, and a request
// for it is refused before any grant; the same profile whose own allow lies inside its block is
// served, so the refusal is of the wider list and not of a profile with two lists.
func TestInlineProfileAllowNeverWidensItsBlock(t *testing.T) {
	t.Parallel()
	block := `"proxy": {"hosts": ["` + gitHubAPIHost + `"], "headers": ["Authorization"], "allow": [{"method": "GET", "pathPrefix": "` + readWidgets + `"}]}`
	entry := func(own string) string {
		return `{"profiles": [{"name": "` + inlineWide + `", "source": "` + inlineBothApp + `", ` + inlineGitHub + `, ` + block + `, "allow": ` + own + `}]}`
	}
	for _, row := range []struct {
		what    string
		own     string
		refused bool
	}{
		{"a profile whose own allow lies inside its block", `[{"method": "GET", "pathPrefix": "` + readWidgets + `"}]`, false},
		{"a profile whose own allow admits a read its block does not", inlineBothBlockAllow, true},
	} {
		t.Run(row.what, func(t *testing.T) {
			t.Parallel()
			r := inlineBroker(t, policyRigOptions{convertLater: true}, entry(row.own))
			set := r.Policy.Get()
			refusal, refused := set.Refused["profile:"+inlineWide]
			_, served := set.Secrets[inlineWide]
			s := r.enrol(t, policyOwner)
			compact := signAgentSecretRequest(t, s.key, r.URL, "the end-to-end policy scenarios", inlineWide)
			status, body := r.call(t, s, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
			if !row.refused {
				if refused || !served || status != http.StatusOK {
					t.Fatalf("%s is served %t, refused %+v, and its request answered %d (code %q); want it served and granted, so the refusal below is of the wider list",
						inlineWide, served, refusal, status, cipherCode(body))
				}
				return
			}
			if served || !refused || refusal.Reason != policy.ReasonProfileAllowOutsideKind || !strings.Contains(refusal.Detail, readGadgets) {
				t.Fatalf("%s is served %t and refused %+v; want it refused %s, naming the row %s its block does not admit",
					inlineWide, served, refusal, policy.ReasonProfileAllowOutsideKind, readGadgets)
			}
			if status != http.StatusForbidden || cipherCode(body) != "PROFILE_REFUSED" || !strings.Contains(decode[wireError](t, body).Error, policy.ReasonProfileAllowOutsideKind) {
				t.Fatalf("a request for %s answered %d (code %q); want 403 PROFILE_REFUSED naming %s", inlineWide, status, cipherCode(body), policy.ReasonProfileAllowOutsideKind)
			}
		})
	}
}
