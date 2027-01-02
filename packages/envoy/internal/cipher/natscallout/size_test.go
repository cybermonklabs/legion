//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

const largestAllowed = 838860

const listedMachines = 5

const unencodableProjects = 96

const noHub = "nats://127.0.0.1:1"

// largeSubjects are the answers with the most denies. Which of them is the largest depends on how many
// projects the lists hold, since the operator's holds more that is not a deny.
var (
	largeKinds    = []config.NATSServiceKind{config.NATSDispatchListener, config.NATSOperator}
	largeSubjects = []answerSubject{
		{kind: "dispatch-listener", step: "first-hold"},
		{kind: "operator", user: natscred.ServiceUser, phase: "held"},
		{kind: "operator", user: "operator-notifications", phase: "held", step: "first-hold"},
	}
)

var sizedKinds = []config.NATSServiceKind{
	config.NATSAuditDrill, config.NATSAuditDrillControl, config.NATSAuditRead, config.NATSBrokerWake,
	config.NATSCaptureRead, config.NATSCatchupAnswer, config.NATSCatchupStore, config.NATSConnectionCut, config.NATSConsumerAge, config.NATSConsumerDrill, config.NATSDaemon, config.NATSDispatch, config.NATSDispatchListener,
	config.NATSFanout, config.NATSFanoutAnswer, config.NATSIntakeReceiver, config.NATSJSRead, config.NATSListener, config.NATSMeasure,
	config.NATSOperator, config.NATSOSSVFind, config.NATSOSSVFindConsumers, config.NATSProbe, config.NATSProofFrontier,
	config.NATSRoleService, config.NATSRoleStorage, config.NATSSessionWatch, config.NATSStepDown, config.NATSTopology, config.NATSWakeAdvisories, config.NATSWebhookListener,
}

func numbered(form string, n int) []string {
	entries := make([]string, n)
	for index := range entries {
		entries[index] = fmt.Sprintf(form, index)
	}
	return entries
}

func longestProjectKeys(n int) []string { return numbered("P%09d", n) }

func sizedMachines() []string { return numbered("example-machine-%d", listedMachines) }

type sizeRig struct {
	*placementRig
	settings                    Settings
	issuer, xkey                nkeys.KeyPair
	userKey, server, serverXKey string
	level                       int
}

func newSizeRig(t *testing.T, url string, keys testnats.CalloutKeys, kinds ...config.NATSServiceKind) *sizeRig {
	t.Helper()
	r := &sizeRig{placementRig: newPlacementRig(t, kinds...)}
	r.session = newSession(t, "01234567-89ab-7cde-8f01-23456789abcd", 15*time.Minute)
	r.session.answer.Person, r.session.answer.Service = "", "example-fleet"
	r.session.answer.Records = oauthwire.TokenRecords{Request: "request", Credential: "credential", SignIn: "sign-in", Registration: "registration", Account: "account"}
	r.deps.Introspect = introspector(r.session)
	r.deps.Paths = pathAnswer(sessionpath.Admission{Path: sessionpath.Legacy, Link: linkOf("ses_a")}, nil, nil)
	r.deps.Label = readLabel(newLabel(t, labelKey(1)))
	caller := r.deps.ServiceToken
	r.deps.ServiceToken = func(ctx context.Context, raw string) (identity.Caller, error) {
		answer, err := caller(ctx, raw)
		answer.Pod = "example-pod"
		return answer, err
	}
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	for index := range r.services {
		entry := &r.services[index]
		if entry.MachineID != "" {
			entry.MachineID = sizedMachines()[index%listedMachines]
		}
		if !entry.AllProjects {
			entry.Projects = longestProjectKeys(1)
		}
	}
	r.settings = serviceSettings(t, url, keys)
	r.settings.Services, r.settings.Account = r.services, config.GlobalNATSAccount
	r.level = slices.Max(OfferedLevels(r.settings))
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	require.NoError(t, err)
	r.issuer, err = newIssuerKey(issuer)
	require.NoError(t, err)
	xkey, err := nkeys.FromCurveSeed([]byte(keys.XKeySeed))
	require.NoError(t, err)
	r.xkey, err = newCurveKey(xkey)
	require.NoError(t, err)
	_, r.userKey = testnats.User(t)
	server, err := nkeys.CreateServer()
	require.NoError(t, err)
	r.server, err = server.PublicKey()
	require.NoError(t, err)
	serverXKey, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	r.serverXKey, err = serverXKey.PublicKey()
	require.NoError(t, err)
	return r
}

// holdDaemon leaves the daemon's projects to the exchange, which lists the first projects keys for each
// issuer of listed.
func (r *sizeRig) holdDaemon(projects int, listed map[string]bool) *config.NATSService {
	at := slices.IndexFunc(r.settings.Services, func(entry config.NATSService) bool { return entry.Kind == config.NATSDaemon })
	entry := &r.settings.Services[at]
	entry.AllProjects = false
	r.deps.DaemonProjects = func(_, issuer string) ([]string, bool) { return longestProjectKeys(projects), listed[issuer] }
	return entry
}

func (r *sizeRig) listing(t *testing.T, projects int) Settings {
	t.Helper()
	settings := r.settings
	settings.Protected = protectedInventory(t, longestProjectKeys(projects), sizedMachines())
	return settings
}

func (r *sizeRig) measured(t *testing.T, settings Settings) map[answerSubject]int {
	t.Helper()
	sizes, err := answerSizes(settings, r.deps, r.level, r.issuer, r.xkey, settings.Account)
	require.NoError(t, err)
	measured := map[answerSubject]int{}
	for _, size := range sizes {
		measured[size.subject] = size.bytes
	}
	require.Len(t, measured, len(sizes))
	return measured
}

func (r *sizeRig) sent(t *testing.T, settings Settings, subject answerSubject) int {
	t.Helper()
	if subject.phase != "" {
		r.setPhase(t, subject.phase)
		defer r.setPhase(t, natsgrant.OperatorPhaseReleased)
	}
	occupant := natslayout.Occupant{Kind: subject.kind, User: subject.user}
	if subject.user == "" {
		occupant.User = config.NATSService{Kind: config.NATSServiceKind(subject.kind)}.User()
	}
	var tags []string
	if subject.step != "" {
		tags = []string{"envoy-layout-" + string(subject.step)}
	}
	req := r.request(t, occupant, tags)
	req.UserNkey, req.ServerID = r.userKey, r.server
	deps := r.deps
	deps.NeedsLayout = subject.step == natslayout.StepNative
	decision, err := Decide(t.Context(), deps, settings.Services, req)
	require.NoError(t, err, "%+v", subject)
	user, refused := admit(settings.Account, settings.Protected, r.level, req, decision, nil, r.deps.now(), r.deps.LoginDraw)
	require.Nil(t, refused, "%+v", subject)
	encoded, err := sign(r.issuer, req, user, nil)
	require.NoError(t, err, "%+v", subject)
	sealed, err := r.xkey.Seal([]byte(encoded), r.serverXKey)
	require.NoError(t, err, "%+v", subject)
	return len(sealed)
}

func sizedSubjects(t *testing.T) []answerSubject {
	t.Helper()
	require.ElementsMatch(t, config.NATSServiceKinds(), sizedKinds, "a kind that this test does not measure")
	var subjects []answerSubject
	for _, step := range []natslayout.Step{"", "first-hold", "containment"} {
		subjects = append(subjects, answerSubject{kind: "session", step: step}, answerSubject{kind: "clickhouse", step: step})
		for _, kind := range sizedKinds {
			if kind != config.NATSOperator {
				subjects = append(subjects, answerSubject{kind: string(kind), step: step})
			}
		}
		for _, phase := range []natsgrant.OperatorPhase{"released", "prepare", "held"} {
			subjects = append(subjects, answerSubject{kind: "operator", user: natscred.ServiceUser, phase: phase, step: step})
		}
		held := []string{natscred.HoldCensusUser}
		for user := range storeOperatorUsers[string(step)] {
			held = append(held, user)
		}
		for _, user := range held {
			subjects = append(subjects, answerSubject{kind: "operator", user: user, phase: "held", step: step})
		}
	}
	for _, row := range reviewed.Placements("native") {
		kind, subject := config.NATSServiceKind(row.Kind), answerSubject{kind: row.Kind, user: row.User, step: "native"}
		switch {
		case row.Kind == "session":
			subjects = append(subjects, subject)
		case kind == config.NATSOperator:
			for _, subject.phase = range []natsgrant.OperatorPhase{"released", "prepare", "held"} {
				if row.User != natscred.HoldCensusUser || subject.phase == "held" {
					subjects = append(subjects, subject)
				}
			}
		case slices.Contains(sizedKinds, kind):
			if row.User == (config.NATSService{Kind: kind}).User() {
				subject.user = ""
			}
			subjects = append(subjects, subject)
		}
	}
	return subjects
}

func atAnyStep(sizes map[answerSubject]int) map[answerSubject]int {
	longest := map[answerSubject]int{}
	for subject, bytes := range sizes {
		subject.step = ""
		longest[subject] = max(bytes, longest[subject])
	}
	return longest
}

func (r *sizeRig) check(settings Settings) error {
	return checkAnswerSize(settings, r.deps, r.level, r.issuer, r.xkey, settings.Account)
}

func (r *sizeRig) largest(t *testing.T, settings Settings) (largest answerSubject, bytes int) {
	t.Helper()
	for _, subject := range largeSubjects {
		if !slices.ContainsFunc(settings.Services, func(entry config.NATSService) bool { return string(entry.Kind) == subject.kind }) {
			continue
		}
		if sent := r.sent(t, settings, subject); sent > bytes {
			largest, bytes = subject, sent
		}
	}
	return largest, bytes
}

func (r *sizeRig) longestAccepted(t *testing.T) int {
	t.Helper()
	const near = 11
	_, one := r.largest(t, r.listing(t, 1))
	_, more := r.largest(t, r.listing(t, near))
	accepted := min(1+(largestAllowed-one)*(near-1)/(more-one), unencodableProjects-2)
	for r.check(r.listing(t, accepted)) != nil {
		accepted--
		require.Positive(t, accepted, "the guard refuses every list")
	}
	for r.check(r.listing(t, accepted+1)) == nil {
		accepted++
		require.Less(t, accepted, unencodableProjects-1, "the guard accepts every list")
	}
	return accepted
}

func TestLoginSizeLimitIsFourFifthsOfTheLongestToken(t *testing.T) {
	t.Parallel()
	require.Equal(t, largestAllowed, answerLimit)
	require.Equal(t, jwt.MaxTokenSize*8/10, answerLimit)
}

func TestLoginSizeOfEachAnswerIsWhatTheServiceSends(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), sizedKinds...)
	settings := r.listing(t, 1)
	sent := map[answerSubject]int{}
	for _, r.deps.StreamsOperatorMade = range []bool{true, false} {
		for _, subject := range sizedSubjects(t) {
			sent[subject] = max(sent[subject], r.sent(t, settings, subject))
		}
	}
	r.deps.LoginDraw = func() float64 { panic("the size guard must not draw a login's length") }
	for _, r.deps.StreamsOperatorMade = range []bool{true, false} {
		measured := r.measured(t, settings)
		for subject, bytes := range measured {
			require.Equal(t, sent[subject], bytes, "%s with the streams made by the operator %t", subject, r.deps.StreamsOperatorMade)
		}
		require.Equal(t, atAnyStep(sent), atAnyStep(measured), "the streams made by the operator %t", r.deps.StreamsOperatorMade)
	}
	r.deps.LoginDraw = func() float64 { return 0 }
	r.deps.StreamsOperatorMade = false
	for _, subject := range sizedSubjects(t) {
		require.Equal(t, sent[subject], r.sent(t, settings, subject), "%s with the shortest login", subject)
	}
	var large []int
	for _, subject := range largeSubjects {
		large = append(large, sent[subject])
	}
	require.Equal(t, slices.Max(slices.Collect(maps.Values(sent))), slices.Max(large), "another answer is the largest")
}

// TestLoginSizeMeasuresTheLongestAccountName names the hub's account by its key, which is longer than the
// name of any account that a layout step places a client in.
func TestLoginSizeMeasuresTheLongestAccountName(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSDaemon)
	pair, err := nkeys.CreateAccount()
	require.NoError(t, err)
	r.settings.Account, err = pair.PublicKey()
	require.NoError(t, err)
	settings := r.listing(t, 1)
	sent := map[answerSubject]int{}
	for _, step := range []natslayout.Step{"", "first-hold", "containment"} {
		for _, kind := range []string{"session", "clickhouse", "daemon"} {
			subject := answerSubject{kind: kind, step: step}
			sent[subject] = r.sent(t, settings, subject)
		}
	}
	require.Equal(t, atAnyStep(sent), atAnyStep(r.measured(t, settings)))
}

// TestLoginSizeMeasuresADaemonHeldToItsProjects lists each project for a daemon whose entry leaves its
// projects to the exchange.
func TestLoginSizeMeasuresADaemonHeldToItsProjects(t *testing.T) {
	t.Parallel()
	const projects = 8
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSDaemon)
	listed := map[string]bool{"": true}
	entry := r.holdDaemon(projects, listed)
	settings := r.listing(t, projects)
	measured := atAnyStep(r.measured(t, settings))
	sent := map[answerSubject]int{}
	for _, step := range []natslayout.Step{"", "first-hold", "containment"} {
		for _, kind := range []string{"session", "clickhouse", "daemon"} {
			subject := answerSubject{kind: kind, step: step}
			sent[subject] = r.sent(t, settings, subject)
		}
	}
	require.Equal(t, atAnyStep(sent), measured)
	daemon := answerSubject{kind: "daemon"}

	entry.Issuers = []string{"first", "second"}
	require.NotContains(t, r.measured(t, settings), daemon, "a daemon that the service admits from no issuer")
	listed["second"] = true
	require.Equal(t, measured, atAnyStep(r.measured(t, settings)), "a daemon that the exchange lists under its second issuer")
}

func TestLoginSizeNamesTheClient(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		subject answerSubject
		want    string
	}{
		{answerSubject{kind: "session"}, "kind session"},
		{answerSubject{kind: "session", step: "containment"}, "kind session (layout step containment)"},
		{answerSubject{kind: "session", path: "native", step: "containment"}, "kind session (path native, layout step containment)"},
		{answerSubject{kind: "jsread", user: "example-user", step: "native"}, "kind jsread (user example-user, layout step native)"},
		{answerSubject{kind: "operator", user: "example-user", phase: "held"}, "kind operator (user example-user, hold phase held)"},
		{answerSubject{kind: "operator", user: "example-user", phase: "held", step: "containment"}, "kind operator (user example-user, hold phase held, layout step containment)"},
	} {
		require.Equal(t, row.want, row.subject.String())
	}
}

func TestLoginSizeLongestAcceptedListIsTheLongestThatFits(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), largeKinds...)
	var longest, fits int
	for _, r.deps.StreamsOperatorMade = range []bool{true, false} {
		longest = r.longestAccepted(t)
		t.Logf("the longest accepted list with the streams made by the operator %t: %d projects and %d machine ids", r.deps.StreamsOperatorMade, longest, listedMachines)
		_, fits = r.largest(t, r.listing(t, longest))
		subject, over := r.largest(t, r.listing(t, longest+1))
		require.LessOrEqual(t, fits, largestAllowed)
		require.Greater(t, over, largestAllowed)

		service, err := start(t.Context(), r.listing(t, longest), r.deps, Decide)
		require.NoError(t, err)
		service.Close()
		_, err = start(t.Context(), r.listing(t, longest+1), r.deps, Decide)
		require.EqualError(t, err, fmt.Sprintf("natscallout: the sign-in answer to %s is %d bytes, and the limit is 838860 bytes; "+
			"it holds the denies of %d projects and %d machine ids, so shorten BROKER_NATS_LEGION_PROJECTS or BROKER_NATS_LISTENER_MACHINE_IDS", subject, over, longest+1, listedMachines))
	}

	every := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), sizedKinds...)
	for _, held := range []bool{false, true} {
		if held {
			every.holdDaemon(longest, map[string]bool{"": true})
		}
		measured := every.measured(t, every.listing(t, longest))
		t.Logf("the answers of %d projects: at most %d bytes, %d to a daemon held to its projects %t", longest, fits, atAnyStep(measured)[answerSubject{kind: "daemon"}], held)
		require.Equal(t, fits, slices.Max(slices.Collect(maps.Values(measured))), "another kind's answer is the largest")
	}
}

func TestLoginSizeOverTheLongestTokenHasNoNumber(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSDispatchListener)
	_, err := start(t.Context(), r.listing(t, unencodableProjects), r.deps, Decide)
	require.EqualError(t, err, fmt.Sprintf("natscallout: the sign-in answer to kind dispatch-listener (layout step first-hold) is over 1 MiB and cannot be encoded, and the limit is 838860 bytes; "+
		"it holds the denies of %d projects and %d machine ids, so shorten BROKER_NATS_LEGION_PROJECTS or BROKER_NATS_LISTENER_MACHINE_IDS", unencodableProjects, listedMachines))
}

func TestLoginSizeStartsWithAShortListAndNoHub(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), sizedKinds...)
	service, err := start(t.Context(), r.listing(t, 1), r.deps, Decide)
	require.NoError(t, err)
	service.Close()
}

// TestLoginSizeNeedsNoLabelKey starts the service before the login's database has given it the labels' key.
func TestLoginSizeNeedsNoLabelKey(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), sizedKinds...)
	settings := r.listing(t, 1)
	labelled := r.measured(t, settings)
	r.deps.Label = func() (func(kind, id string) string, ReadResult) { return nil, NoAnswer }
	require.Equal(t, labelled, r.measured(t, settings))
	service, err := start(t.Context(), settings, r.deps, Decide)
	require.NoError(t, err)
	service.Close()
	r.deps.Label = nil
	for subject, bytes := range r.measured(t, settings) {
		require.Less(t, bytes, labelled[subject], "%s without labels", subject)
	}
}

func TestLoginSizeCountsASessionsNativeGrant(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t))
	settings := r.listing(t, 1)
	require.NotContains(t, atAnyStep(r.measured(t, settings)), answerSubject{kind: "session", path: sessionpath.Native})
	r.deps.NativeGrant = natsgrant.NativeSession
	r.deps.Paths = pathAnswer(sessionpath.Admission{Path: sessionpath.Native, Link: linkOf("ses_a")}, nil, nil)
	r.deps.Lists = listAnswer("example-list", nil, nil)
	measured := r.measured(t, settings)
	require.Equal(t, r.sent(t, settings, answerSubject{kind: "session", step: "native"}), measured[answerSubject{kind: "session", path: sessionpath.Native, step: "native"}])
	for _, step := range []natslayout.Step{"first-hold", "containment"} {
		require.NotContains(t, measured, answerSubject{kind: "session", path: sessionpath.Native, step: step}, "an answer that the service does not give")
		_, err := Decide(t.Context(), r.deps, settings.Services, r.request(t, natslayout.Occupant{Kind: natslayout.KindSession}, []string{stepTags[string(step)]}))
		requirePathRefusal(t, err, r.session.id, labelPathTryAgain)
	}
	r.deps.NativeGrant = func(string, string) (natsgrant.Permissions, error) {
		return natsgrant.Permissions{Publish: numbered("example.%0100d", 6000), Subscribe: []string{"example.>"}}, nil
	}
	require.ErrorContains(t, r.check(settings), "kind session (path native")
}

func TestLoginSizeCountsOnlyWhatTheDeploymentAdmits(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSDaemon)
	r.deps.ClickHouseIssuer = ""
	kinds := func() (kinds []string) {
		for subject := range r.measured(t, r.listing(t, 1)) {
			if !slices.Contains(kinds, subject.kind) {
				kinds = append(kinds, subject.kind)
			}
		}
		return kinds
	}
	require.ElementsMatch(t, []string{"session", "daemon"}, kinds())
	r.settings.Services[0].AllProjects = false
	require.ElementsMatch(t, []string{"session"}, kinds(), "an entry whose every client is refused")
}

func TestLoginSizeRefusesAKindItDoesNotKnow(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSDaemon)
	r.settings.Services[0].Kind = "example-kind"
	require.ErrorContains(t, r.check(r.listing(t, 1)), "example-kind")
}

func TestLoginSizeReturnsAnotherFailureToSignAsItself(t *testing.T) {
	t.Parallel()
	r := newSizeRig(t, noHub, testnats.NewCalloutKeys(t))
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	r.issuer = user
	_, want := sign(user, Request{UserNkey: r.userKey, ServerID: r.server}, jwt.NewUserClaims(r.userKey), nil)
	require.Error(t, want)
	require.Equal(t, want, r.check(r.listing(t, 1)))
}
