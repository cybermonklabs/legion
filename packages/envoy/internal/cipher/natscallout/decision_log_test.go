//go:build unix

package natscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

const (
	hashForm   = "^[0-9a-f]{32}$"
	cutAccount = "system:serviceaccount:example-ns:example-broker"
)

func TestASignedAndAnUnsignedAnswerHaveOneHash(t *testing.T) {
	t.Parallel()
	now := time.Now()
	label := newLabel(t, labelKey(0))
	grant, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	labels := []string{label("token", "a-token"), label("person", "person@example.com")}
	answered := func(now time.Time, left time.Duration, grant natsgrant.Permissions) *jwt.UserClaims {
		_, key := testnats.User(t)
		user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), Request{UserNkey: key, IssuedAt: now, Received: now},
			Decision{Name: "session/ses_a", Grant: grant, Expires: now.Add(left), Labels: labels}, nil, now, nil)
		require.Nil(t, refused)
		return user
	}
	reversed := func(list []string) []string {
		list = slices.Clone(list)
		slices.Reverse(list)
		return list
	}

	signed := answered(now, 10*time.Minute, grant)
	before := rightsHash(signed)
	require.Regexp(t, hashForm, before)
	issuer, _ := newIssuer(t)
	_, err = signed.Encode(issuer)
	require.NoError(t, err)
	require.NotEmpty(t, signed.Issuer, "the control: signing set no field")
	require.Equal(t, before, rightsHash(signed), "the signature changed the hash")

	unsigned := answered(now.Add(time.Hour), 5*time.Minute, natsgrant.Permissions{Publish: reversed(grant.Publish), Subscribe: reversed(grant.Subscribe),
		PublishDeny: reversed(grant.PublishDeny), SubscribeDeny: reversed(grant.SubscribeDeny)})
	published := slices.Clone(unsigned.Pub.Allow)
	require.NotEqual(t, signed.Pub.Allow, published, "the control: both answers have one order")
	require.Equal(t, before, rightsHash(unsigned))
	require.Equal(t, published, unsigned.Pub.Allow, "the hash put the answer's own list in another order")

	hash, _, _ := labelsHash(labels)
	require.Regexp(t, hashForm, hash)
	again, _, _ := labelsHash(reversed(labels))
	require.Equal(t, hash, again)
}

func TestTheHashOfTheRightsHasTheKeyOfTheLabels(t *testing.T) {
	t.Parallel()
	user := jwt.NewUserClaims("UUSER")
	rightsBy := func(label func() (func(kind, id string) string, ReadResult)) string {
		return (&answerer{deps: Deps{Label: label}}).line(Request{}, user, Decision{}, nil, receipt{}, time.Time{}).Rights
	}
	one := rightsBy(readLabel(newLabel(t, labelKey(0))))
	require.NotEqual(t, one, rightsBy(readLabel(newLabel(t, labelKey(1)))), "the same rights have one hash by two keys")
	require.Equal(t, one, rightsBy(readLabel(newLabel(t, labelKey(0)))))
	require.Regexp(t, "^envoy-rights:[0-9a-f]{32}$", one)
	require.Empty(t, rightsBy(func() (func(kind, id string) string, ReadResult) { return nil, NoAnswer }), "rights without the key")
}

func eachField(value reflect.Value, name string, visit func(name string, field reflect.Value)) {
	if value.Kind() != reflect.Struct {
		visit(name, value)
		return
	}
	for i := range value.NumField() {
		eachField(value.Field(i), strings.TrimPrefix(name+"."+value.Type().Field(i).Name, "."), visit)
	}
}

func another(t *testing.T, value reflect.Value) reflect.Value {
	t.Helper()
	changed := reflect.New(value.Type()).Elem()
	switch value.Kind() {
	case reflect.String:
		changed.SetString(value.String() + "x")
	case reflect.Int, reflect.Int64:
		changed.SetInt(value.Int() + 1)
	case reflect.Bool:
		changed.SetBool(!value.Bool())
	case reflect.Pointer:
		changed.Set(reflect.New(value.Type().Elem()))
	case reflect.Slice:
		changed.Set(reflect.Append(value, another(t, reflect.Zero(value.Type().Elem()))))
	case reflect.Struct:
		changed.Field(0).Set(another(t, changed.Field(0)))
	default:
		t.Fatalf("the test knows no other value of %s", value.Type())
	}
	return changed
}

func TestEachRightChangesTheHash(t *testing.T) {
	t.Parallel()
	claims := jwt.NewUserClaims("UUSER")
	want := rightsHash(claims)
	var unchanged []string
	eachField(reflect.ValueOf(claims).Elem(), "", func(name string, field reflect.Value) {
		kept := reflect.New(field.Type()).Elem()
		kept.Set(field)
		field.Set(another(t, field))
		if rightsHash(claims) == want {
			unchanged = append(unchanged, name)
		}
		field.Set(kept)
	})
	require.ElementsMatch(t, []string{
		"ClaimsData.Audience", "ClaimsData.Expires", "ClaimsData.ID", "ClaimsData.IssuedAt", "ClaimsData.Issuer", "ClaimsData.Name",
		"ClaimsData.NotBefore", "ClaimsData.Subject",
		"User.PublicKey", "User.GenericFields.Tags", "User.GenericFields.Type", "User.GenericFields.Version",
	}, unchanged, "the fields of the claims that do not change the hash")

	label := newLabel(t, labelKey(0))
	labels := []string{label("token", "a-token")}
	before, link, list := labelsHash(labels)
	require.Empty(t, link+list)
	for _, kind := range []string{"token", "credential", "signin", "registration", "binding", "person", "service", "pod"} {
		require.True(t, IsLabelKind(kind), kind)
		hash, _, _ := labelsHash(append(slices.Clone(labels), label(kind, "another")))
		require.NotEqual(t, before, hash, "a label of the kind %s does not change the hash", kind)
	}
	path, held := label("path", "a-link"), label("list", "a-list")
	hash, link, list := labelsHash([]string{path, labels[0], held})
	require.Equal(t, []string{before, path, held}, []string{hash, link, list})
}

var labelsOfNoDecision = []string{
	labelBrokerUnreachable, labelHoldUncheckable, labelHoldUnknown, labelLoginDatabase, labelPathTryAgain,
	labelBudget, labelWaitingBound, labelServiceFailed, labelDeadlinePassed,
}

func TestEachLabelSaysWhetherItDecided(t *testing.T) {
	t.Parallel()
	decided := []string{
		labelNoCredential, labelTokenNotLive, labelMembershipHeld, labelKeyMismatch, labelNotASession, labelProofInvalid, labelNoExpiry,
		labelBadSessionID, labelServiceToken, labelTokenTooLong, labelServiceNotListed, labelHeldToProjects, labelSystemSubject,
		labelOpenDirection, labelUnsealed, labelUserJWTInvalid, labelLayoutUnknown, labelOperatorNotHeld, labelConnectionCutHeld,
		labelPathGetNewToken, labelPathNotMoved, labelPathAnotherList, labelServiceEnded, labelPathNotHere, labelNoAccount, labelProgram,
	}
	file, err := parser.ParseFile(token.NewFileSet(), "decide.go", nil, 0)
	require.NoError(t, err)
	var labels []string
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || !strings.HasPrefix(spec.Names[0].Name, "label") || len(spec.Values) != 1 {
			return true
		}
		if text, ok := spec.Values[0].(*ast.BasicLit); ok && text.Kind == token.STRING {
			label, err := strconv.Unquote(text.Value)
			require.NoError(t, err)
			labels = append(labels, label)
		}
		return true
	})
	require.ElementsMatch(t, slices.Concat(labelsOfNoDecision, decided), labels, "the labels of decide.go, each of which this test has to place")
	for _, label := range labels {
		require.Equal(t, slices.Contains(labelsOfNoDecision, label), undecided(refuse(label, "")), label)
	}
	require.True(t, undecided(refuse(labelNotSent, "")))
	require.True(t, undecided(refuse(labelServiceToken, "").because(fmt.Errorf("verify: %w", oidc.ErrIssuerUnavailable))))
	require.False(t, undecided(refuse(labelServiceToken, "").because(errors.New("the token did not verify"))))
	require.True(t, undecided(refuse(labelOperatorNotHeld, "").because(errNoHoldRow)))
}

type signInRow struct {
	name      string
	deps      Deps
	ctx       context.Context
	req       Request
	past      *Refusal
	unsent    bool
	want      signinlog.Line
	wireError string
}

func signIns(t *testing.T) []signInRow {
	t.Helper()
	now := time.Now()
	label := newLabel(t, labelKey(0))
	a := newSession(t, "ses_a", 15*time.Minute)
	a.answer.Records.Credential = "a-credential"
	on := func(path sessionpath.Path) Deps {
		return Deps{Introspect: introspector(a), Paths: onPath(path), NativeGrant: natsgrant.NativeSession, Lists: listAnswer("a-list", nil, nil), Label: readLabel(label)}
	}
	refusedPath := func(code string) Deps {
		deps := on(sessionpath.Legacy)
		deps.Paths = pathAnswer(sessionpath.Admission{}, &sessionpath.Refused{Code: code}, nil)
		return deps
	}
	anotherList := on(sessionpath.Native)
	anotherList.Lists = listAnswer("", []string{"access"}, nil)
	holdUnknown := on(sessionpath.Legacy)
	hold := &holdStub{}
	hold.set(holdAnswer{err: errors.New("the database gives no answer")})
	holdUnknown.Hold = NewHoldView(hold.read, newHoldSigner(t).HoldKeys, nil, nil)

	issuer, issuerPublic := newIssuer(t)
	clickHouse, _ := clickHouseJWT(t, issuer, now, now.Add(time.Hour))
	clickHouseRequest := serviceRequest(clickHouse)
	clickHouseRequest.User = natscred.ClickHouseUser
	service := Deps{Label: readLabel(label), LoginDraw: func() float64 { return 0 }, ClickHouseIssuer: issuerPublic, ServiceToken: serviceTokens(map[string]platformToken{
		"listener-token": {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)},
		"cut-token":      {account: cutAccount, issued: now, expiry: now.Add(time.Hour)},
	})}
	programs := service
	programs.NeedsLayout, programs.programs, programs.ServiceToken = true, examplePrograms(), serviceTokens(map[string]platformToken{
		signedFor(t, programCluster, programAccount): {account: programAccount, issued: now, expiry: now.Add(time.Hour)},
		signedFor(t, programCluster, agentAccount):   {account: agentAccount, issued: now, expiry: now.Add(time.Hour)},
	})
	unreadHold := service
	unreadHold.Hold = holdUnknown.Hold
	unreadLabels := service
	unreadLabels.Label = func() (func(kind, id string) string, ReadResult) { return nil, NoAnswer }
	unreadEnds := service
	unreadEnds.Ended = func(context.Context, string, string, time.Time) (bool, error) {
		return false, errors.New("the database gives no answer")
	}
	unreadBoth := unreadEnds
	unreadBoth.Label = unreadLabels.Label
	noIssuer := Deps{ServiceToken: func(context.Context, string) (identity.Caller, error) {
		return identity.Caller{}, fmt.Errorf("verify: %w", oidc.ErrIssuerUnavailable)
	}}

	link, list := label("path", linkOf("a-link")), label("list", "a-list")
	session := a.request(t, "nonce-of-the-session")
	listener, operator := serviceRequest("listener-token"), serviceRequest("operator-token")
	census, cut := operator, serviceRequest("cut-token")
	census.User, cut.User = natscred.HoldCensusUser, natscred.ConnectionCutUser
	letIn := func(kind, user string, lasts int64) signinlog.Line {
		return signinlog.Line{Kind: kind, User: user, Answer: signinlog.Yes, Lasts: lasts}
	}
	withoutReading := func(unread string, lasts int64) signinlog.Line {
		line := letIn("service", natscred.ServiceUser, lasts)
		line.Unread = unread
		return line
	}
	cutWithoutTheHold := letIn("service", natscred.ConnectionCutUser, 900)
	cutWithoutTheHold.Unread = "hold"
	onLegacy, onNative := letIn("session", "", 600), letIn("session", "", 600)
	onLegacy.Path, onLegacy.Link = "legacy", link
	onNative.Path, onNative.Link, onNative.List = "native", link, list
	refusedAs := func(kind, label string) signinlog.Line {
		return signinlog.Line{Kind: kind, Answer: label, Undecided: slices.Contains(labelsOfNoDecision, label)}
	}
	rows := []signInRow{
		{name: "let in: a session on legacy", deps: on(sessionpath.Legacy), req: session, want: onLegacy},
		{name: "let in: a session on native", deps: on(sessionpath.Native), req: session, want: onNative},
		{name: "let in: a service whose login is drawn at its shortest", deps: service, req: listener, want: letIn("service", natscred.ServiceUser, 900)},
		{name: "let in: ClickHouse", deps: service, req: clickHouseRequest, want: letIn("clickhouse", natscred.ClickHouseUser, 900)},
		{name: "let in: a program", deps: programs, req: programRequest(signedFor(t, programCluster, programAccount)), want: letIn("program", natscred.ProgramUser, 600)},
		{name: "refused: an agent of a pod as a program", deps: programs, req: programRequest(signedFor(t, programCluster, agentAccount)), want: refusedAs("program", "program_not_admitted")},
		{name: "let in: the operator", deps: service, req: operator, want: withoutReading("", 600)},
		{name: "let in: the operator with an unread key", deps: unreadLabels, req: operator, want: withoutReading("labels", 600)},
		{name: "let in: the operator with unread ends", deps: unreadEnds, req: operator, want: withoutReading("ends", 60)},
		{name: "let in: the operator with both unread", deps: unreadBoth, req: operator, want: withoutReading("ends labels", 60)},
		{name: "let in: the operator with an unread hold", deps: unreadHold, req: operator, want: withoutReading("hold", 600)},
		{name: "let in: the login that cuts with an unread hold", deps: unreadHold, req: cut, want: cutWithoutTheHold},
		{name: "a user for the hold alone with an unread hold", deps: unreadHold, req: census, want: signinlog.Line{Kind: "service", Answer: "operator_user_not_held", Undecided: true}},
		{name: "a user for the hold alone without a hold", deps: service, req: census, want: refusedAs("service", "operator_user_not_held")},
		{name: "not sent", deps: on(sessionpath.Native), req: session, unsent: true, want: signinlog.Line{Kind: "session", Answer: "not_sent", Undecided: true}},
		{name: "past the waiting bound", deps: on(sessionpath.Native), req: session, past: waitingRefusal(1), want: refusedAs("session", "waiting_bound")},
		{name: "an issuer that cannot be reached", deps: noIssuer, req: listener, want: signinlog.Line{Kind: "service", Answer: "service_token_not_verified", Undecided: true}},
		{name: "a hold that cannot be read", deps: holdUnknown, req: session, want: refusedAs("session", "hold_unknown")},
		{name: "a token that was told another path", deps: refusedPath(sessionpath.RefusedGetNewToken), req: session, want: refusedAs("session", "path_get_new_token")},
		{name: "a session that is not moved", deps: refusedPath(sessionpath.RefusedNotMoved), req: session, want: refusedAs("session", "path_not_moved")},
		{name: "a path that cannot be read", deps: refusedPath(sessionpath.RefusedTryAgain), req: session, want: refusedAs("session", "path_try_again")},
		{name: "another list", deps: anotherList, req: session, want: refusedAs("session", "path_another_list")},
	}
	for _, row := range refusals(t) {
		rows = append(rows, signInRow{name: "refused: " + row.name, deps: row.deps, ctx: row.ctx, req: row.req, want: refusedAs(credentialKind(row.req), row.label)})
	}
	return rows
}

type signInStand struct {
	issuer, xkey, server, curve                nkeys.KeyPair
	xkeyPublic, serverPublic, curvePublic, box string
	replies                                    *nats.Subscription
	inventory                                  *natsgrant.ProtectedConsumers
}

func newSignInStand(t *testing.T) *signInStand {
	t.Helper()
	_, url := testnats.Start(t)
	conn, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	s := &signInStand{box: conn.NewRespInbox(), inventory: fixtureInventory(t)}
	s.replies, err = conn.SubscribeSync(s.box)
	require.NoError(t, err)
	s.issuer, _ = newIssuer(t)
	made := func(key nkeys.KeyPair, err error) (nkeys.KeyPair, string) {
		require.NoError(t, err)
		public, err := key.PublicKey()
		require.NoError(t, err)
		return key, public
	}
	s.xkey, s.xkeyPublic = made(nkeys.CreateCurveKeys())
	s.curve, s.curvePublic = made(nkeys.CreateCurveKeys())
	s.server, s.serverPublic = made(nkeys.CreateServer())
	return s
}

func (s *signInStand) message(t *testing.T, userKey string, row signInRow) *nats.Msg {
	t.Helper()
	claims := jwt.NewAuthorizationRequestClaims(userKey)
	claims.UserNkey, claims.Server.ID, claims.Server.Tags = userKey, s.serverPublic, row.req.ServerTags
	claims.ConnectOptions.Token, claims.ConnectOptions.SignedNonce = row.req.Token, row.req.Sig
	claims.ConnectOptions.Username, claims.ConnectOptions.Password = row.req.User, row.req.Password
	claims.ClientInformation.Nonce, claims.ClientInformation.Host = row.req.Nonce, row.req.Host
	encoded, err := claims.Encode(s.server)
	require.NoError(t, err)
	sealed, err := s.curve.Seal([]byte(encoded), s.xkeyPublic)
	require.NoError(t, err)
	msg := &nats.Msg{Sub: s.replies, Reply: s.box, Data: sealed, Header: nats.Header{serverXKeyHeader: {s.curvePublic}}}
	if row.unsent {
		msg.Sub = nil
	}
	return msg
}

func (s *signInStand) reply(t *testing.T) *jwt.AuthorizationResponseClaims {
	t.Helper()
	reply, err := s.replies.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	opened, err := s.curve.Open(reply.Data, s.xkeyPublic)
	require.NoError(t, err)
	answer, err := jwt.DecodeAuthorizationResponseClaims(string(opened))
	require.NoError(t, err)
	return answer
}

func (s *signInStand) signIn(t *testing.T, row signInRow, handler slog.Handler) signinlog.Line {
	t.Helper()
	deps := row.deps
	clk, own := deps.Clock.(*clocktest.Fake)
	if !own {
		clk = clocktest.New(time.Now())
	}
	deps.Clock, deps.Log, deps.Program, deps.Hub = clk, slog.New(handler), "cipher", "native"
	a := &answerer{
		issuer: s.issuer, xkey: s.xkey, account: config.GlobalNATSAccount, protected: s.inventory, level: natslevel.Newest(), deps: deps,
		services: append(slices.Clone(holdServices), config.NATSService{Kind: config.NATSConnectionCut, Account: inCluster(cutAccount), AllProjects: true}),
		decide: func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
			clk.Advance(7 * time.Millisecond)
			return Decide(ctx, deps, services, req)
		},
		clock: clk, drops: &drops{}, hub: newHubClock(),
		dropped: &tally{}, refusals: &tally{}, failures: &tally{}, unread: &tally{}, shortTokens: &tally{}, sessions: &refusedSessions{clock: clk},
		release: "legion@example", decisions: newWaitingLines(1, 1),
	}
	received := receipt{at: clk.Now(), now: deps.now()}
	settled := refuseWith(row.past)
	if row.past == nil {
		ctx := row.ctx
		if ctx == nil {
			ctx = t.Context()
		}
		settled = a.decideWithin(ctx, &turn{deciding: make(chan struct{}, 1), committing: make(chan struct{}, 1), ends: received.at.Add(decideBudget)})
	}
	_, userKey := testnats.User(t)
	a.answer(s.message(t, userKey, row), received, settled)
	a.reportDecisions()

	want := row.want
	want.At, want.Took = received.at.UnixMilli(), clk.Now().Sub(received.at).Milliseconds()
	want.Program, want.Release, want.Hub, want.Level = "cipher", "legion@example", "native", natslevel.Newest()
	want.Connection, want.Server = userKey, s.serverPublic
	if row.unsent {
		return want
	}
	answer := s.reply(t)
	if want.Answer != signinlog.Yes {
		if row.wireError != "" {
			require.Equal(t, row.wireError, answer.Error)
			require.Empty(t, answer.Jwt)
		}
		require.NotEmpty(t, answer.Error, "the sign-in was let in")
		return want
	}
	require.Empty(t, answer.Error)
	user, err := jwt.DecodeUserClaims(answer.Jwt)
	require.NoError(t, err)
	want.Name, want.Account = user.Name, user.Audience
	if label, _ := row.deps.Label(); label != nil {
		want.Rights = label("rights", rightsHash(user))
	}
	want.Labels, _, _ = labelsHash(slices.DeleteFunc(slices.Clone(user.Tags), natslevel.IsTag))
	return want
}

func linesIn(t *testing.T, log string) []signinlog.Line {
	t.Helper()
	var lines []signinlog.Line
	for text := range strings.Lines(log) {
		var members map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(text), &members))
		if string(members["message"]) != strconv.Quote(signinlog.Message) {
			continue
		}
		var line signinlog.Line
		require.NoError(t, json.Unmarshal(members[signinlog.Member], &line))
		lines = append(lines, line)
	}
	return lines
}

func TestEachAnswerHasItsLine(t *testing.T) {
	t.Parallel()
	stand := newSignInStand(t)
	for _, row := range signIns(t) {
		t.Run(row.name, func(t *testing.T) {
			written := &logtest.Buffer{}
			want := stand.signIn(t, row, logging.NewCloudHandlerThrough(written, logmask.Writer))
			lines := linesIn(t, written.String())
			require.Len(t, lines, 1)
			line := lines[0]
			if line.Person != "none" {
				require.Regexp(t, `^p_[0-9a-f]{16}$`, line.Person)
			}
			require.NotContains(t, strings.ToLower(written.String()), "person@example.com")
			require.Contains(t, []string{"full", "limited", "unknown"}, line.MemberKind)
			require.Equal(t, want.Answer, line.Reason)
			line.Person, line.MemberKind, line.Reason = "", "", ""
			require.Equal(t, want, line)
		})
	}
}

func TestTheSignInLogAttributesTheTokenWithoutChangingTheAnswer(t *testing.T) {
	t.Parallel()
	stand := newSignInStand(t)
	full := newSession(t, "ses_full", 15*time.Minute).saysMember(t, "full")
	fullHeld := newSession(t, "ses_full_held", 15*time.Minute).saysMember(t, "full")
	fullHeld.answer.Held = true
	limited := newSession(t, "ses_limited", 15*time.Minute).saysMember(t, "limited")
	limited.answer.Held = true
	var loggedPerson string
	for _, row := range []struct {
		name, person, member, answer, wireError string
		signedIn                                *session
		unsent                                  bool
	}{
		{name: "full admitted", person: "person@example.com", member: "full", answer: "yes", signedIn: full},
		{name: "full refused", person: "person@example.com", member: "full", answer: "membership_held",
			wireError: "membership held: Dispatch holds the token's person", signedIn: fullHeld},
		{name: "limited refused", person: "person@example.com", member: "limited", answer: "membership_held",
			wireError: "membership held: Dispatch holds the token's person", signedIn: limited},
		{name: "no credential refused", person: "none", member: "unknown", answer: "no_credential", wireError: "no credential this hub admits"},
		{name: "full answer not sent", person: "person@example.com", member: "full", answer: "not_sent", signedIn: full, unsent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			written := &logtest.Buffer{}
			request := Request{}
			if row.signedIn != nil {
				request = row.signedIn.request(t, "nonce-of-the-session")
			}
			stand.signIn(t, signInRow{
				deps: Deps{Introspect: introspector(full, fullHeld, limited), Label: readLabel(newLabel(t, labelKey(0)))},
				req:  request, want: signinlog.Line{Answer: row.answer}, wireError: row.wireError, unsent: row.unsent,
			}, logging.NewCloudHandlerThrough(written, logmask.Writer))
			logs := logtest.JSONLines(t, written.String())
			require.Len(t, logs, 1)
			require.Equal(t, signinlog.Message, logs[0]["message"])
			line := logs[0]["sign_in"].(map[string]any)
			t.Log(written.String())
			require.Equal(t, row.answer, line["answer"])
			if row.person == "none" {
				require.Equal(t, "none", line["person"])
			} else {
				require.Regexp(t, `^p_[0-9a-f]{16}$`, line["person"])
				if loggedPerson == "" {
					loggedPerson = line["person"].(string)
				}
				require.Equal(t, loggedPerson, line["person"])
			}
			require.NotContains(t, strings.ToLower(written.String()), "person@example.com")
			require.Equal(t, row.member, line["member_kind"])
			require.Equal(t, row.answer, line["reason"])
		})
	}
}

func TestNoLineHoldsASecret(t *testing.T) {
	t.Parallel()
	stand := newSignInStand(t)
	for _, row := range signIns(t) {
		t.Run(row.name, func(t *testing.T) {
			unmasked := &logtest.Buffer{}
			stand.signIn(t, row, slog.NewJSONHandler(unmasked, nil))
			require.Contains(t, unmasked.String(), signinlog.Message)
			proof, _ := base64.RawURLEncoding.DecodeString(row.req.Sig)
			for name, secret := range map[string]string{"token": row.req.Token, "signature": row.req.Sig, "proof": string(proof), "password": row.req.Password, "nonce": row.req.Nonce} {
				if secret != "" {
					require.NotContains(t, unmasked.String(), secret, "the log holds the %s", name)
				}
			}
		})
	}
}

//nolint:paralleltest // the hub must read each answer within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestALogThatStandsStillHoldsUpNobody(t *testing.T) {
	const letIn, refused = 20, 10
	keys := testnats.NewCalloutKeys(t)
	server, url := startDebugCalloutServer(t, keys)
	live := newSession(t, "ses_live", 15*time.Minute)
	log, written := newStalledLog(), &logtest.Buffer{}
	deps := Deps{Introspect: introspector(live), Program: "cipher", Log: slog.New(logging.NewCloudHandlerThrough(io.MultiWriter(log, written), logmask.Writer))}
	service := startWithStalledLogger(t, url, keys, deps, log, replicaSlots(1), replicaLines(5, 2))
	stallWithALine(t, server, url, log, noCredentialReason)
	for i := range refused - 1 {
		requireRefusedAtOnce(t, server, url, fmt.Sprintf("#%d after the log stalled", i+1), noCredentialReason)
	}
	for range letIn {
		requireLiveAdmittedAtOnce(t, url, live, "a line stuck on the log")
	}
	requireHoldsNothing(t, service)
	log.release()
	service.Close()

	lines := linesIn(t, written.String())
	admitted := 0
	for _, line := range lines {
		if line.Answer == signinlog.Yes {
			admitted++
		}
	}
	past := map[string]float64{}
	for _, line := range logtest.JSONLines(t, written.String()) {
		if line["message"] == "natscallout: sign-ins without a line" {
			require.Equal(t, "cipher", line["program"])
			for _, sort := range []string{"let_in", "refused"} {
				count, _ := line[sort].(float64)
				past[sort] += count
			}
		}
	}
	require.Equal(t, 5, admitted, "the lines of the sign-ins that were let in")
	require.Equal(t, float64(letIn-5), past["let_in"])
	require.Equal(t, float64(letIn+refused), float64(len(lines))+past["let_in"]+past["refused"], "%d lines, and past them %v", len(lines), past)
}
