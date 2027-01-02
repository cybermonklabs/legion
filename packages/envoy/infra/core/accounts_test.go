package core_test

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/natslayout/verify"
)

var updateStepGoldens = flag.Bool("update-step-goldens", false, "rewrite the step renders' goldens in testdata")

func stepRenderInput(t *testing.T, step natslayout.Step) core.Authorization {
	t.Helper()
	a := defaultRenderInput(t)
	a.Layout, a.EdgeMachines = step, []string{stepEdgeMachine}
	for i := range a.Users {
		a.Users[i].Publish = core.WithPublishDeny(a.Users[i].Publish, fanoutDenies)
	}
	return a
}

func renderedStep(t *testing.T, a core.Authorization) string {
	t.Helper()
	text, err := a.Render(hubHeader)
	require.NoError(t, err, "the %s render", a.Layout)
	return text
}

func unverifiedRender(t *testing.T, a core.Authorization, l natslayout.Layout) string {
	t.Helper()
	text, err := core.UnverifiedRender(a, hubHeader, l)
	require.NoError(t, err, "the unverified %s render", l.Step)
	return text
}

type renderedImport struct {
	service       bool
	from, subject string
	local, prefix string
}

type renderedAccount struct {
	jetStream      bool
	imports        []renderedImport
	serviceExports map[string]string
	users          int
}

func renderedAccounts(t *testing.T, text string) map[string]renderedAccount {
	t.Helper()
	parsed, err := conf.Parse(text)
	require.NoError(t, err, "nats-server's parser refuses the render")
	block, ok := parsed["accounts"].(map[string]any)
	require.True(t, ok, "the render declares no accounts block")
	out := map[string]renderedAccount{}
	for name, raw := range block {
		fields := raw.(map[string]any)
		a := renderedAccount{serviceExports: map[string]string{}}
		a.jetStream = fields["jetstream"] == "enabled"
		if users, ok := fields["users"].([]any); ok {
			a.users = len(users)
		}
		exports, _ := fields["exports"].([]any)
		for _, e := range exports {
			export := e.(map[string]any)
			if subject, ok := export["service"].(string); ok {
				response, _ := export["response_type"].(string)
				a.serviceExports[subject] = response
			}
		}
		imports, _ := fields["imports"].([]any)
		for _, i := range imports {
			entry := i.(map[string]any)
			var r renderedImport
			ref, service := entry["service"].(map[string]any)
			if !service {
				ref = entry["stream"].(map[string]any)
			}
			r.service = service
			r.from, r.subject = ref["account"].(string), ref["subject"].(string)
			r.local = r.subject
			if to, ok := entry["to"].(string); ok {
				r.local = to
			}
			r.prefix, _ = entry["prefix"].(string)
			a.imports = append(a.imports, r)
		}
		out[name] = a
	}
	return out
}

func requireRenderRefusal(t *testing.T, err error, rule verify.Rule, subject string) {
	t.Helper()
	require.Error(t, err, "the render passed")
	var refused *core.InputError
	require.True(t, errors.As(err, &refused), "%v is a core.InputError", err)
	require.Equal(t, "accountLayout", refused.Input)
	var joined interface{ Unwrap() []error }
	require.True(t, errors.As(err, &joined), "%v joins no refusals", err)
	var refusals []verify.Refusal
	for _, member := range joined.Unwrap() {
		r, ok := member.(verify.Refusal)
		require.True(t, ok, "%v is no verify.Refusal, so the verifier did not refuse it", member)
		refusals = append(refusals, r)
	}
	require.True(t, slices.ContainsFunc(refusals, func(r verify.Refusal) bool { return r.Rule == rule && r.Subject == subject }),
		"no %s refusal of %s among %v", rule, subject, refusals)
}

var (
	controlReads  = []string{"$JS.API.STREAM.INFO.ENVOY_CONTROL", "$JS.API.STREAM.MSG.GET.ENVOY_CONTROL"}
	transferReads = []string{"$JS.API.STREAM.INFO.KV_envoy_transfers", "$JS.API.STREAM.MSG.GET.KV_envoy_transfers"}
)

func accountReplies(machineID string) []string {
	var replies []string
	for _, word := range natslayout.StoreAccountWords() {
		replies = append(replies, natsgrant.ListenerAccountReplyPrefix(machineID, word)+".>")
	}
	return replies
}

func TestTheDefaultRenderIsMainsButTheBarrierDenyAndTheLeaderReads(t *testing.T) {
	t.Parallel()
	a := defaultRenderInput(t)
	require.Equal(t, natslayout.StepNone, a.Layout)
	text, err := a.Render(hubHeader)
	require.NoError(t, err)
	main := golden(t, defaultRenderGolden)
	require.NotEqual(t, main, text, "the head renders main's text: the barrier deny is missing")

	barriers := []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}
	withoutBarriers := text
	for _, entry := range slices.Concat(barriers, []string{natsgrant.FanoutAsk, natsgrant.FanoutDispatchAnswers + ".>"}) {
		withoutBarriers = strings.ReplaceAll(withoutBarriers, `, "`+entry+`"`, "")
	}
	reply := bus.DispatchRedeliveryReplyPrefix + ">"
	request := bus.DispatchRedeliverySubject
	queue := request + " " + bus.DispatchRedeliveryQueue
	for _, row := range []struct {
		entry string
		count int
	}{
		{request, 2},
		{reply, 3},
		{queue, 1},
	} {
		entry := `, "` + row.entry + `"`
		require.Equal(t, row.count, strings.Count(withoutBarriers, entry), "%s grant count", row.entry)
		withoutBarriers = strings.ReplaceAll(withoutBarriers, entry, "")
	}
	lines := strings.Split(withoutBarriers, "\n")
	for i := 1; i < len(lines); i++ {
		switch strings.TrimSpace(lines[i-1]) {
		case "# example-listener", "# example-listener-host", "# example-edge":
			lines[i] = strings.Replace(lines[i], `, "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"`, "", 1)
		case "# example-webhook":
			lines[i] = strings.Replace(lines[i],
				`"$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES", "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"`,
				`"$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES"`, 1)
			lines[i] = strings.Replace(lines[i],
				`"envoy.ci.receipts.>", "$JS.API.STREAM.INFO.ENVOY_CI_EVENTS"`,
				`"envoy.ci.receipts.>", "$JS.API.STREAM.INFO.ENVOY_CI_COPIES", "$JS.API.STREAM.INFO.ENVOY_CI_EVENTS"`, 1)
		}
	}
	withoutCopyInfo := strings.Join(lines, "\n")
	recordReaders := []string{"example-listener", "example-listener-host", "example-webhook", "example-dispatch", "example-edge"}
	records := `, "` + strings.Join(transferReads, `", "`) + `"`
	require.Equal(t, len(recordReaders), strings.Count(withoutCopyInfo, records), "the render's lists that hold the reads of the records of moves")
	recordReplies := `, "` + bus.TransferReplyPrefix + `>"`
	require.Equal(t, len(recordReaders)-1, strings.Count(withoutCopyInfo, recordReplies), "the render's subscribes of the replies about the records of moves")
	withoutCopyInfo = strings.NewReplacer(records, "", recordReplies, "").Replace(withoutCopyInfo)
	reads := `, "` + strings.Join(controlReads, `", "`) + `"`
	require.Equal(t, 1, strings.Count(withoutCopyInfo, reads), "the render's lists that hold the two reads")
	replies := `, "` + natsgrant.DispatchReplyPrefix("example-dispatch") + `.>"`
	require.Equal(t, 1, strings.Count(withoutCopyInfo, replies), "the render's subscribes of Dispatch's reply prefix")
	listeners := []string{"example-listener", "example-listener-host", "example-webhook", "example-dispatch"}
	for _, listener := range listeners {
		own := `, "` + strings.Join(accountReplies(listener), `", "`) + `"`
		require.Equal(t, 1, strings.Count(withoutCopyInfo, own), "the render's subscribes of %s's account replies", listener)
		withoutCopyInfo = strings.Replace(withoutCopyInfo, own, "", 1)
	}
	defaultText := strings.Replace(strings.NewReplacer(reads, "", replies, "").Replace(withoutCopyInfo), "  timeout: 2\n", "", 1)
	if *updateStepGoldens {
		require.NoError(t, os.WriteFile(filepath.Join("testdata", defaultRenderGolden), []byte(defaultText), 0o644))
		main = defaultText
	}
	requireSameText(t, main, defaultText)
	users, err := core.ConfUsers([]byte(text))
	require.NoError(t, err)
	for _, u := range users {
		require.Empty(t, core.AdmittedSubjects(u.Publish, barriers), "%s may publish a barrier", u.Name)
		require.Empty(t, core.AdmittedSubjects(u.Publish, []string{native.SessionListPrefix + "ses_a"}), "%s may publish a list", u.Name)
		for _, read := range controlReads {
			holds := u.Publish != nil && slices.Contains(u.Publish.Allow, read)
			require.Equal(t, u.Name == "example-dispatch", holds, "%s's publish allow holds %s", u.Name, read)
		}
		for _, read := range transferReads {
			holds := u.Publish != nil && slices.Contains(u.Publish.Allow, read)
			require.Equal(t, slices.Contains(recordReaders, u.Name), holds, "%s's publish allow holds %s", u.Name, read)
		}
		hears := u.Subscribe != nil && slices.Contains(u.Subscribe.Allow, bus.TransferReplyPrefix+">")
		require.Equal(t, u.Name != "example-edge" && slices.Contains(recordReaders, u.Name), hears, "%s subscribes to the replies about the records of moves", u.Name)
		webhook, dispatch := u.Name == "example-webhook", u.Name == "example-dispatch"
		require.Equal(t, webhook || dispatch, u.Publish != nil && slices.Contains(u.Publish.Allow, request), "%s may ask Dispatch about redelivery", u.Name)
		require.Equal(t, dispatch, u.Publish != nil && slices.Contains(u.Publish.Allow, reply), "%s may answer a redelivery request", u.Name)
		require.Equal(t, webhook || dispatch, u.Subscribe != nil && slices.Contains(u.Subscribe.Allow, reply), "%s may read a redelivery answer", u.Name)
		require.Equal(t, dispatch, u.Subscribe != nil && slices.Contains(u.Subscribe.Allow, queue), "%s may serve redelivery requests", u.Name)
		outboxReply := natsgrant.DispatchReplyPrefix("example-dispatch") + ".>"
		holds := u.Subscribe != nil && slices.Contains(u.Subscribe.Allow, outboxReply)
		require.Equal(t, dispatch, holds, "%s's subscribe allow holds %s", u.Name, outboxReply)
	}

	require.NotContains(t, text, "accounts {")
	require.NotContains(t, text, "server_tags")
	for _, form := range natsgrant.FlowControlDenyForms() {
		require.NotContains(t, text, form, "a rendered grant takes a flow-control entry")
	}

	t.Run("no-roll", func(t *testing.T) {
		t.Parallel()
		without := defaultRenderInput(t)
		at := slices.IndexFunc(without.Users, func(u core.User) bool { return u.Name == "example-dispatch" })
		require.GreaterOrEqual(t, at, 0, "defaultRenderInput holds no Dispatch user")
		publish := *without.Users[at].Publish
		publish.Allow = slices.DeleteFunc(slices.Clone(publish.Allow), func(s string) bool { return slices.Contains(controlReads, s) })
		require.Len(t, publish.Allow, len(without.Users[at].Publish.Allow)-len(controlReads), "Dispatch's user holds the two reads")
		subscribe := *without.Users[at].Subscribe
		subscribe.Allow = slices.DeleteFunc(slices.Clone(subscribe.Allow), func(s string) bool { return s == natsgrant.DispatchReplyPrefix("example-dispatch")+".>" })
		require.Len(t, subscribe.Allow, len(without.Users[at].Subscribe.Allow)-1, "Dispatch's user subscribes its reply prefix")
		without.Users[at].Publish, without.Users[at].Subscribe = &publish, &subscribe
		for i, u := range without.Users {
			if u.Publish == nil || !slices.Contains(recordReaders, u.Name) {
				continue
			}
			publish := *u.Publish
			publish.Allow = slices.DeleteFunc(slices.Clone(publish.Allow), func(s string) bool { return slices.Contains(transferReads, s) })
			require.Len(t, publish.Allow, len(u.Publish.Allow)-len(transferReads), "%s holds the reads of the records of moves", u.Name)
			subscribe := *u.Subscribe
			subscribe.Allow = slices.DeleteFunc(slices.Clone(subscribe.Allow), func(s string) bool { return s == bus.TransferReplyPrefix+">" })
			if slices.Contains(listeners, u.Name) {
				own, held := accountReplies(u.Name), len(subscribe.Allow)
				subscribe.Allow = slices.DeleteFunc(subscribe.Allow, func(s string) bool { return slices.Contains(own, s) })
				require.Len(t, subscribe.Allow, held-len(own), "%s subscribes its account replies", u.Name)
			}
			without.Users[i].Publish, without.Users[i].Subscribe = &publish, &subscribe
		}
		with, err := core.PodTemplateAnnotations(defaultRenderInput(t))
		require.NoError(t, err)
		bare, err := core.PodTemplateAnnotations(without)
		require.NoError(t, err)
		require.Equal(t, bare, with, "the pod-template annotations with the reads, the reply prefix and the account replies and without them")
	})
}

// The render of each declared step is the text the seam that skips the verifier writes for the
// step's declaration from TopologyInputs: the live tests start their servers from that seam, so
// what they prove holds for the render a hub applies.
func TestTheRenderIsTheUnverifiedRender(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, step)
			l := declaredStep(t, step, productionInputs(t, a.EdgeMachines))
			requireSameText(t, unverifiedRender(t, a, l), renderedStep(t, a))
		})
	}
}

// Each step renders its golden: the accounts block in the declaration's order, every static user in
// CLIENTS, the callout's account CLIENTS, and the step's tag.
func TestEachStepRendersItsGolden(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			text := renderedStep(t, stepRenderInput(t, step))
			path := filepath.Join("testdata", "authorization-"+string(step)+".golden")
			if *updateStepGoldens {
				require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
			}
			requireSameText(t, golden(t, "authorization-"+string(step)+".golden"), text)
			accounts := renderedAccounts(t, text)
			clients := accounts[natslayout.ClientsAccount]
			require.Equal(t, len(defaultRenderInput(t).Users), clients.users, "every static user sits in CLIENTS")
			for name, account := range accounts {
				if name != natslayout.ClientsAccount {
					require.Zero(t, account.users, "%s holds a static user", name)
				}
			}
			require.Contains(t, text, `    account: "`+natslayout.ClientsAccount+`"`+"\n")
			require.Contains(t, text, `server_tags: ["`+natslayout.StepTag(step)+`"]`+"\n")
		})
	}
}

func requireImportsAreDeclared(t *testing.T, l natslayout.Layout, text string) {
	t.Helper()
	accounts := renderedAccounts(t, text)
	require.Len(t, accounts, len(l.Accounts))
	for _, declared := range l.Accounts {
		var services []renderedImport
		for _, i := range accounts[declared.Name].imports {
			if i.service {
				services = append(services, i)
			}
		}
		require.Len(t, services, len(declared.ServiceImports), "%s's service imports", declared.Name)
		for k, want := range declared.ServiceImports {
			got := services[k]
			require.Equal(t, want.From, got.from, "%s's import of %s", declared.Name, want.Subject)
			require.Equal(t, want.Subject, got.subject, "%s's service import %d", declared.Name, k)
			require.Equal(t, want.Subject, got.local, "%s's import of %s arrives under another name", declared.Name, want.Subject)
		}
	}
}

func TestEveryRenderedServiceImportKeepsItsName(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, step)
			requireImportsAreDeclared(t, declaredStep(t, step, productionInputs(t, a.EdgeMachines)), renderedStep(t, a))
		})
	}
}

func fixtureStoreLayout() natslayout.Layout {
	return natslayout.Layout{
		Step:           natslayout.StepContainment,
		CalloutAccount: natslayout.ClientsAccount,
		Accounts: []natslayout.Account{
			{Name: natslayout.JetStreamAccount, Why: "fixture", JetStream: &natslayout.JetStream{Streams: []string{bus.Stream}}},
			{Name: natslayout.StoreAccount, Why: "fixture", JetStream: &natslayout.JetStream{Streams: []string{outcomesStream}}},
			{Name: natslayout.ClientsAccount, Why: "fixture"},
		},
	}
}

func TestNoMessageReachesTwoServiceImports(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, step)
			l := declaredStep(t, step, productionInputs(t, a.EdgeMachines))
			require.NoError(t, core.DeliveryRefusal(renderedStep(t, a), deliveryInputsOf(l)))
		})
	}

	a := stepRenderInput(t, natslayout.StepContainment)
	t.Run("server-import", func(t *testing.T) {
		t.Parallel()
		l := fixtureStoreLayout()
		layoutServiceImport(t, &l, natslayout.JetStreamAccount, natslayout.StoreAccount, outcomesInfo)
		err := core.DeliveryRefusal(unverifiedRender(t, a, l), deliveryInputsOf(l))
		requireDeliveryFault(t, err, verify.RuleDoubleDelivery, "server-import", natslayout.JetStreamAccount, outcomesInfo)
	})
}

var staticUserKinds = map[string]string{
	"example-listener":      natsgrant.KindListener,
	"example-listener-host": natsgrant.KindListener,
	"example-webhook":       natsgrant.KindWebhookListener,
	"example-dispatch":      natsgrant.KindDispatch,
	"example-host":          natsgrant.KindListener,
	"example-daemon":        natsgrant.KindDaemon,
	"example-edge":          natsgrant.KindEdgeListener,
	"example-sessions":      natslayout.KindSession,
}

// Each independently reviewed supported operation of each static user of the production input
// fixture that crosses (reviewed.SupportedOperations) crosses at the first hold: its subject lies
// under a service import of CLIENTS in the rendered text from an account that holds JetStream. The
// inventory is the reviewed rows, never the users' grants, so a broad allow adds no operation and
// no family to it.
func TestEveryStoreOperationOfTheStaticUsersCrossesIntoCLIENTS(t *testing.T) {
	t.Parallel()
	a := stepRenderInput(t, natslayout.StepFirstHold)
	accounts := renderedAccounts(t, renderedStep(t, a))
	clients := accounts[natslayout.ClientsAccount]
	step := string(natslayout.StepFirstHold)
	judged := 0
	for _, u := range a.Users {
		kind, ok := staticUserKinds[u.Name]
		if !ok {
			continue
		}
		for _, operation := range reviewed.SupportedOperations() {
			if operation.Kind != kind || !operation.Crosses || !operation.AppliesTo(step) {
				continue
			}
			judged++
			crosses := slices.ContainsFunc(clients.imports, func(i renderedImport) bool {
				return i.service && server.SubjectMatchesFilter(operation.Subject, i.local) && accounts[i.from].jetStream
			})
			require.True(t, crosses, "%s's %s of %s (%s) crosses into no store account from CLIENTS", u.Name, operation.Operation, operation.Subject, kind)
		}
	}
	require.NotZero(t, judged, "no reviewed operation of a static user")
}

type mutatedLayoutRow struct {
	name    string
	step    natslayout.Step
	mutate  func(t *testing.T, l *natslayout.Layout, a *core.Authorization)
	rule    verify.Rule
	subject string
}

func mutatedLayoutRows() []mutatedLayoutRow {
	firstHold, containment := natslayout.StepFirstHold, natslayout.StepContainment
	jetStream, clients, store := natslayout.JetStreamAccount, natslayout.ClientsAccount, natslayout.StoreAccount
	mapped := func(subject string, local natslayout.Local) func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, jetStream, clients, subject, local)
		}
	}
	imported := func(subject string) func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, jetStream, store, subject)
		}
	}
	dispatchAllows := func(subject string) func(t *testing.T, _ *natslayout.Layout, a *core.Authorization) {
		return func(t *testing.T, _ *natslayout.Layout, a *core.Authorization) {
			k := slices.IndexFunc(a.Users, func(u core.User) bool { return u.Name == "example-dispatch" })
			require.GreaterOrEqual(t, k, 0, "the input holds no Dispatch user")
			publish := *a.Users[k].Publish
			publish.Allow = append(slices.Clone(publish.Allow), subject)
			a.Users[k].Publish, a.Users[k].Kind = &publish, core.KindDispatch
		}
	}
	const controlKeyGet = "$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.visibility"
	return []mutatedLayoutRow{
		{"map-authority-pass", firstHold, mapped("ordinary.x", natslayout.MapTo("notifications.envoy.authority.pass")), verify.RuleProtectedStreamImport, "notifications.envoy.authority.pass"},
		{"prefix-authority-pass", firstHold, mapped("pass", natslayout.WithPrefix("notifications.envoy.authority")), verify.RuleProtectedStreamImport, "notifications.envoy.authority.pass"},
		{"map-kept-session", firstHold, mapped("ordinary.x", natslayout.MapTo("notifications.envoy.kept.session.p1.s1")), verify.RuleProtectedStreamImport, "notifications.envoy.kept.session.p1.s1"},
		{"map-dollar-placeholder", firstHold, mapped("ordinary.*.>", natslayout.MapTo("notifications.envoy.$1.session.>")), verify.RuleProtectedStreamImport, "notifications.envoy.*.session.>"},
		{"map-wildcard-function", firstHold, mapped("ordinary.*.>", natslayout.MapTo("notifications.envoy.{{wildcard(1)}}.session.>")), verify.RuleProtectedStreamImport, "notifications.envoy.*.session.>"},
		{"map-partial-overlap", firstHold, mapped("ordinary.*", natslayout.MapTo("notifications.envoy.kept.$1.p1")), verify.RuleProtectedStreamImport, "notifications.envoy.kept.*.p1"},
		{"map-store-key", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, store, clients, "ordinary.x", natslayout.MapTo("$KV.envoy_role_outcomes.head.c1"))
		}, verify.RuleJetStreamAccountImport, "$KV.envoy_role_outcomes.head.c1"},
		{"flow-control-without-a-create", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, store, outcomesFlowFirst)
		}, verify.RuleFlowControlExport, outcomesFlowFirst},
		{"flow-control-in-the-domain-form", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, store, outcomesFlowSecond)
		}, verify.RuleFlowControlExport, outcomesFlowSecond},
		{"static-user-in-clickhouse", firstHold, func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			l.Placements = append(l.Placements, natslayout.Placement{Occupant: natslayout.Occupant{Kind: natslayout.KindStatic, User: a.Users[0].Name}, Account: natslayout.ClickHouseAccount})
		}, verify.RuleStaticUserAccount, natslayout.KindStatic + "/example-listener"},
		{"double-delivery-declared", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, jetStream, "$JS.API.STREAM.INFO.*")
		}, verify.RuleDoubleDelivery, "$JS.API.STREAM.INFO.*"},
		{"double-delivery-server-import", containment, imported("$JS.API.STREAM.INFO." + outcomesStream), verify.RuleDoubleDelivery, "$JS.API.STREAM.INFO." + outcomesStream},
		{"double-delivery-flow-control-pair", containment, func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			imported(outcomesFlowFirst)(t, l, a)
			imported(outcomesFlowSecond)(t, l, a)
		}, verify.RuleDoubleDelivery, outcomesFlowSecond},
		{"same-name-jsapi-into-js-account", containment, imported(outcomesInfo), verify.RuleDoubleDelivery, outcomesInfo},
		{"same-name-reset-into-js-account", containment, imported(outcomesReset), verify.RuleDoubleDelivery, outcomesReset},
		{"static-dispatch-direct-get", firstHold, dispatchAllows("$JS.API.DIRECT.GET.ENVOY_CONTROL.>"), verify.RuleControlDirectGet, "$JS.API.DIRECT.GET.ENVOY_CONTROL.>"},
		{"static-dispatch-direct-get-key", firstHold, dispatchAllows(controlKeyGet), verify.RuleControlDirectGet, controlKeyGet},
		{"static-dispatch-direct-get-wildcard", firstHold, dispatchAllows("$JS.API.DIRECT.GET.*.>"), verify.RuleControlDirectGet, "$JS.API.DIRECT.GET.*.>"},
		{"static-dispatch-jsapi", firstHold, dispatchAllows("$JS.API.>"), verify.RuleControlDirectGet, "$JS.API.>"},
	}
}

func TestTheRenderRefusesWhatTheVerifierRefuses(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		a := stepRenderInput(t, step)
		_, err := core.RenderLayout(a, declaredStep(t, step, edgeInputs()))
		require.NoError(t, err, "the unmutated %s declaration", step)
	}
	for _, row := range mutatedLayoutRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, row.step)
			l := declaredStep(t, row.step, edgeInputs())
			row.mutate(t, &l, &a)
			text, err := core.RenderLayout(a, l)
			require.Empty(t, text, "a refused layout rendered text")
			requireRenderRefusal(t, err, row.rule, row.subject)
		})
	}
}

// A layout step places every client the callout admits, so a step on an authorization with no
// callout is refused naming accountLayout, and the edge machines a step's exports name are refused
// without a step, naming accountLayoutEdgeMachines. Validate, which a VM hub and the ECS service
// share, refuses neither.
func TestALayoutNeedsACallout(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			a := hubShaped()
			a.Layout = step
			require.NoError(t, a.Validate())
			_, err := a.Render(hubHeader)
			requireInputError(t, err, "accountLayout", "needs authCallout")
		})
	}
	t.Run("edge-machines-without-a-step", func(t *testing.T) {
		t.Parallel()
		a := defaultRenderInput(t)
		a.EdgeMachines = []string{stepEdgeMachine}
		require.NoError(t, a.Validate())
		_, err := a.Render(hubHeader)
		requireInputError(t, err, "accountLayoutEdgeMachines", "accountLayout")
	})
}

// A layout step has no placement for a static clickHouse user: in the callout's account CLIENTS its
// subscription of every reply inbox would receive every other client's replies, and the event
// store's reader is a callout kind, which Cipher places. So at each step a hub with a keyed
// clickHouse user after defaultRenderInput's nine users renders nothing, refused as an InputError
// naming accountLayout, the step and the user by its input path, users[9], and never by its name.
// Rows <step>-input: the same reader marked by the clickHouse input alone (core.User.ClickHouse),
// with no rules and no kind of its own, is refused the same at each step.
// default: with no step the same hub renders, the user's key among the rendered users.
func TestALayoutRefusesAStaticClickHouseUser(t *testing.T) {
	t.Parallel()
	const name = "example-clickhouse"
	for _, reader := range []struct {
		suffix string
		user   func(*testing.T, string) core.User
	}{{"", clickHouseUser}, {"-input", clickHouseInputUser}} {
		for _, step := range layoutSteps {
			t.Run(string(step)+reader.suffix, func(t *testing.T) {
				t.Parallel()
				a := stepRenderInput(t, step)
				a.Users = append(slices.Clone(a.Users), reader.user(t, name))
				require.NoError(t, a.Validate())
				text, err := a.Render(hubHeader)
				require.Empty(t, text, "a refused render wrote a text")
				requireInputError(t, err, "accountLayout", "users[9]")
				require.ErrorContains(t, err, `"`+string(step)+`"`)
				require.NotContains(t, err.Error(), name)
			})
		}
	}
	t.Run("default", func(t *testing.T) {
		t.Parallel()
		a := defaultRenderInput(t)
		reader := clickHouseUser(t, name)
		a.Users = append(slices.Clone(a.Users), reader)
		text, err := a.Render(hubHeader)
		require.NoError(t, err)
		require.Contains(t, text, `"nkey": "`+reader.NKey+`"`)
	})
}

// Each refusal Render returns at a layout step names, as a core.InputError, the input whose fault
// it refuses, by core's path for it: the clustered hub's schema path, but core's callout, which the
// hubs name authCallout. So a caller finds that input with errors.As and never by reading the
// message. The rows are the refusals of Render and the functions it calls that no other row
// asserts at a layout step; each plants one fault in a base that renders at both steps and
// requires the refusal's Input. Validate's refusals of the callout's fields and of
// privateProjects, and the held render's refusal of a user whose kind it does not know, come
// before the step is read, so a step refuses what the single-account render refuses.
// clickhouse-nkey, clickhouse-publish, clickhouse-subscribe: Validate's refusals of a user the
// clickHouse input marks (core.User.ClickHouse), added as users[9] with no nkey, or with publish or
// subscribe beside clickHouse, name that field of users[9]; a keyed clickHouse user is refused at
// each step on its own, and the refusal of its field comes first. An edge machine id that holds a
// wildcard, that the edge listener refuses for its escape character, or that is named twice is
// named by its index, for a repeat its second mention's. unknown-step: a
// step natslayout does not declare names accountLayout. declaration/containment: a declaration
// input the layout refuses fails the containment cut's render naming accountLayout, on the
// declaration's own refusal and not the verifier's, which refuses the same import there.
// topology-rows: an error of the source of the declaration's inputs, which Render takes from
// natslayout.TopologyInputs, so that only a fault of topology's own rows causes it, names no input
// at either step: the refusal wraps core.ErrTopologyRows and the source's own error, and is no
// core.InputError.
func TestEachRenderRefusalNamesItsInput(t *testing.T) {
	t.Parallel()
	private := func(_ *testing.T, step natslayout.Step) core.Authorization {
		a := privateOnly()
		a.Layout = step
		return a
	}
	for _, step := range layoutSteps {
		for _, base := range []func(*testing.T, natslayout.Step) core.Authorization{stepRenderInput, private} {
			_, err := base(t, step).Render(hubHeader)
			require.NoError(t, err, "a row's base must render at %s for its refusal to mean anything", step)
		}
	}
	refuses := func(t *testing.T, text string, err error, input string) {
		t.Helper()
		require.Empty(t, text, "a refused render wrote a text")
		var refused *core.InputError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, input, refused.Input, "the input that %v names", err)
	}
	callout := func(change func(c *core.AuthCallout)) func(a *core.Authorization) {
		return func(a *core.Authorization) { change(a.Callout) }
	}
	reader := clickHouseInputUser(t, "example-clickhouse")
	clickHouse := func(change func(u *core.User)) func(a *core.Authorization) {
		return func(a *core.Authorization) {
			u := reader
			change(&u)
			a.Users = append(slices.Clone(a.Users), u)
		}
	}
	for _, row := range []struct {
		name  string
		base  func(*testing.T, natslayout.Step) core.Authorization
		fault func(a *core.Authorization)
		input string
	}{
		{"callout-issuer", stepRenderInput, callout(func(c *core.AuthCallout) { c.Issuer = "" }), "callout"},
		{"callout-xkey-missing", stepRenderInput, callout(func(c *core.AuthCallout) { c.XKey = "" }), "callout"},
		{"callout-xkey-not-curve", stepRenderInput, callout(func(c *core.AuthCallout) { c.XKey = calloutIssuer }), "callout"},
		{"callout-service-user-unkeyed", stepRenderInput, callout(func(c *core.AuthCallout) { c.ServiceUser = "example-nobody" }), "callout"},
		{"callout-service-user-no-auth-user", stepRenderInput, callout(func(c *core.AuthCallout) { c.ServiceUser = "example-sessions" }), "callout"},
		{"private-without-callout", private, func(a *core.Authorization) { a.Callout = nil }, "privateProjects"},
		{"private-no-auth-user", private, func(a *core.Authorization) {
			a.Users, a.NoAuthUser = append(a.Users, hubShaped().Users[4]), "example-sessions"
		}, "privateProjects"},
		{"private-service-user-wide", private, func(a *core.Authorization) { a.Users[0].Publish = &core.Rules{Allow: []string{">"}} }, "privateProjects"},
		{"private-client-user", private, func(a *core.Authorization) { a.Users = append(a.Users, hubShaped().Users[1]) }, "privateProjects"},
		{"held-unknown-kind", stepRenderInput, func(a *core.Authorization) { a.Held = true }, "heldRender"},
		{"clickhouse-nkey", stepRenderInput, clickHouse(func(u *core.User) { u.NKey = "" }), "users[9].nkey"},
		{"clickhouse-publish", stepRenderInput, clickHouse(func(u *core.User) { u.Publish = &core.Rules{Allow: []string{">"}} }), "users[9].publish"},
		{"clickhouse-subscribe", stepRenderInput, clickHouse(func(u *core.User) { u.Subscribe = &core.Rules{Allow: []string{"_INBOX.>"}} }), "users[9].subscribe"},
		{"edge-wildcard", stepRenderInput, func(a *core.Authorization) { a.EdgeMachines = []string{"*", stepEdgeMachine} }, "accountLayoutEdgeMachines[0]"},
		{"edge-listener-refused", stepRenderInput, func(a *core.Authorization) {
			a.EdgeMachines = []string{stepEdgeMachine, "host%2Eexample"}
		}, "accountLayoutEdgeMachines[1]"},
		{"edge-named-twice", stepRenderInput, func(a *core.Authorization) {
			a.EdgeMachines = []string{stepEdgeMachine, "example-other-edge", stepEdgeMachine}
		}, "accountLayoutEdgeMachines[2]"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, step := range layoutSteps {
				t.Run(string(step), func(t *testing.T) {
					t.Parallel()
					a := row.base(t, step)
					row.fault(&a)
					text, err := a.Render(hubHeader)
					refuses(t, text, err, row.input)
				})
			}
		})
	}

	t.Run("unknown-step", func(t *testing.T) {
		t.Parallel()
		a := stepRenderInput(t, natslayout.StepFirstHold)
		a.Layout = "serving"
		text, err := a.Render(hubHeader)
		refuses(t, text, err, "accountLayout")
	})

	t.Run("topology-rows", func(t *testing.T) {
		t.Parallel()
		fault := errors.New("natslayout: fan-out's reader of example.stream names no durable")
		faulty := func([]string) (natslayout.Inputs, error) { return natslayout.Inputs{}, fault }
		for _, step := range layoutSteps {
			t.Run(string(step), func(t *testing.T) {
				t.Parallel()
				a := stepRenderInput(t, step)
				_, err := core.RenderFrom(a, hubHeader, natslayout.TopologyInputs)
				require.NoError(t, err, "the base must render from topology's rows for the row's refusal to mean anything")
				text, err := core.RenderFrom(a, hubHeader, faulty)
				require.Empty(t, text, "a refused render wrote a text")
				require.ErrorIs(t, err, core.ErrTopologyRows)
				require.ErrorIs(t, err, fault)
				var named *core.InputError
				if errors.As(err, &named) {
					t.Fatalf("%v names the input %q, which no input caused", err, named.Input)
				}
			})
		}
	})

	t.Run("declaration", func(t *testing.T) {
		t.Parallel()
		t.Run(string(natslayout.StepContainment), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, natslayout.StepContainment)
			in := productionInputs(t, a.EdgeMachines)
			_, err := core.RenderStep(a, in)
			require.NoError(t, err, "the base's inputs must render for the row's refusal to mean anything")
			const directGet = "$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.witness"
			in.CatchupStorageCalls = append(slices.Clone(in.CatchupStorageCalls), natslayout.CatchupStorageCall{Call: directGet, Target: "ENVOY_CONTROL", Response: natslayout.ResponseSingleton})
			text, err := core.RenderStep(a, in)
			refuses(t, text, err, "accountLayout")
			var refusal verify.Refusal
			require.False(t, errors.As(err, &refusal), "%v holds the verifier's refusal, not the declaration's", err)
		})
	})
}

// The step's tag sits in CalloutLines, which the clustered hub's callout annotation hashes, so a
// change of step changes the pod template and rolls the pods: the annotation differs between no
// step, the first hold and the containment cut. The deny-render annotation, whose digest holds each
// user's name and denies alone, is one across the three, since a step moves users and changes no
// deny.
func TestAStepChangeRollsThePods(t *testing.T) {
	t.Parallel()
	steps := append([]natslayout.Step{natslayout.StepNone}, layoutSteps...)
	seen := map[string]natslayout.Step{}
	var deny string
	for k, step := range steps {
		a := defaultRenderInput(t)
		a.Layout, a.StaticPublishDeny = step, fanoutDenies
		lines := a.CalloutLines()
		if step == natslayout.StepNone {
			require.NotContains(t, lines, natslayout.StepTagPrefix)
		} else {
			require.Contains(t, lines, natslayout.StepTag(step), "the callout lines hold no step tag")
		}
		annotations, err := core.PodTemplateAnnotations(a)
		require.NoError(t, err)
		callout := annotations[core.AuthCalloutAnnotation]
		require.NotContains(t, seen, callout, "%s and %s carry one callout annotation", step, seen[callout])
		seen[callout] = step
		if k == 0 {
			deny = annotations[core.DenyRenderAnnotation]
			require.NotEmpty(t, deny, "the render with no step carries no deny-render annotation")
			continue
		}
		require.Equal(t, deny, annotations[core.DenyRenderAnnotation], "%s carries another deny-render annotation than the render with no step", step)
	}
}

func TestTheCatchupStorageInputAddsImportsToTheCatchupStoreAlone(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, step)
			in := productionInputs(t, a.EdgeMachines)
			in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{
				Call: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_MAILBOXES.fixture-reader", Target: "ENVOY_MAILBOXES", Response: natslayout.ResponseStream,
			})
			with, err := core.RenderStep(a, in)
			require.NoError(t, err, "the render with catch-up's storage calls")
			empty := in
			empty.CatchupStorageCalls = nil
			without, err := core.RenderStep(a, empty)
			require.NoError(t, err, "the render with no catch-up storage calls")
			got, bare := renderedAccounts(t, with), renderedAccounts(t, without)
			l := declaredStep(t, step, in)
			holder := func(stream string) string {
				i := slices.IndexFunc(l.Accounts, func(a natslayout.Account) bool {
					return a.JetStream != nil && slices.Contains(a.JetStream.Streams, stream)
				})
				require.GreaterOrEqual(t, i, 0, "%s holds no %s", step, stream)
				return l.Accounts[i].Name
			}
			info := "$JS.API.INFO"
			want := []renderedImport{{service: true, from: natslayout.JetStreamAccount, subject: info, local: info}}
			for _, c := range in.CatchupStorageCalls {
				from := holder(c.Target)
				want = append(want, renderedImport{service: true, from: from, subject: c.Call, local: c.Call})
				response := ""
				if c.Response == natslayout.ResponseStream {
					response = "stream"
				}
				require.Equal(t, response, got[from].serviceExports[c.Call], "the response type of %s's export of %s", from, c.Call)
			}
			require.ElementsMatch(t, want, got[natslayout.CatchupStoreAccount].imports)
			require.Len(t, got, len(bare))
			for name, account := range bare {
				if name != natslayout.CatchupStoreAccount {
					require.ElementsMatch(t, account.imports, got[name].imports, "%s's imports", name)
				}
			}
		})
	}
	t.Run("refused-row", func(t *testing.T) {
		t.Parallel()
		const roleDeadLetters = "notifications.envoy.deadletter.r.*.*"
		a := stepRenderInput(t, natslayout.StepFirstHold)
		in := productionInputs(t, a.EdgeMachines)
		in.CatchupStreamSubjects[bus.Stream] = append(in.CatchupStreamSubjects[bus.Stream], roleDeadLetters)
		in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: roleDeadLetters, Target: bus.Stream, Response: natslayout.ResponseSingleton})
		_, err := core.RenderStep(a, in)
		requireRenderRefusal(t, err, verify.RuleClassification, roleDeadLetters)
	})

	t.Run("control-leader-reads", func(t *testing.T) {
		t.Parallel()
		for step, holder := range map[natslayout.Step]string{natslayout.StepFirstHold: "JETSTREAM", natslayout.StepContainment: "STORE"} {
			a := stepRenderInput(t, step)
			in := productionInputs(t, a.EdgeMachines)
			for _, read := range controlReads {
				in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: read, Target: "ENVOY_CONTROL", Response: natslayout.ResponseSingleton})
			}
			text, err := core.RenderStep(a, in)
			require.NoError(t, err, "the %s render with the control store's leader reads", step)
			imports := renderedAccounts(t, text)[natslayout.CatchupStoreAccount].imports
			for _, read := range controlReads {
				require.Contains(t, imports, renderedImport{service: true, from: holder, subject: read, local: read}, "%s: CATCHUP_STORE's imports", step)
			}
		}
	})

	t.Run("control-direct-get", func(t *testing.T) {
		t.Parallel()
		const directGet = "$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.witness"
		a := stepRenderInput(t, natslayout.StepFirstHold)
		in := productionInputs(t, a.EdgeMachines)
		in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: directGet, Target: "ENVOY_CONTROL", Response: natslayout.ResponseSingleton})
		text, err := core.RenderStep(a, in)
		require.Empty(t, text, "a refused input rendered text")
		var refused *core.InputError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, "accountLayout", refused.Input)
		require.ErrorContains(t, err, directGet, "the refusal names the row")
		var refusal verify.Refusal
		require.False(t, errors.As(err, &refusal), "%v holds the verifier's refusal, not the declaration's", err)
	})
}

// A private hub's step render holds one server_tags line with both the private-projects tag and
// the step's tag, since nats-server's parser keeps only the last of two server_tags keys
// (conf/parse.go at v2.15.4), and the authorization request a server started from it sends the
// auth service carries both.
func TestAPrivateHubsStepRenderKeepsBothTags(t *testing.T) {
	t.Parallel()
	a := privateOnly()
	a.Layout = natslayout.StepFirstHold
	text, err := a.Render(header)
	require.NoError(t, err)
	path := filepath.Join("testdata", "authorization-first-hold-private.golden")
	if *updateStepGoldens {
		require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
	}
	requireSameText(t, golden(t, "authorization-first-hold-private.golden"), text)
	tagLines := regexp.MustCompile(`(?m)^server_tags:.*$`).FindAllString(text, -1)
	require.Equal(t, []string{`server_tags: ["` + natsgrant.PrivateProjectsServerTag + `", "` + natslayout.StepTag(natslayout.StepFirstHold) + `"]`}, tagLines)
	require.ElementsMatch(t, []string{natsgrant.PrivateProjectsServerTag, natslayout.StepTag(natslayout.StepFirstHold)},
		[]string(authorizationRequestTags(t, true, natslayout.StepFirstHold)))
}
