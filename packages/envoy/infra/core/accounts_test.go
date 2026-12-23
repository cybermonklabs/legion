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
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/natslayout/verify"
	"github.com/sjawhar/envoy/topology"
)

var updateStepGoldens = flag.Bool("update-step-goldens", false, "rewrite the step renders' goldens in testdata")

// stepRenderInput is defaultRenderInput rendering step, with its edge listener's machine id.
func stepRenderInput(t *testing.T, step natslayout.Step) core.Authorization {
	t.Helper()
	a := defaultRenderInput(t)
	a.Layout, a.EdgeMachines = step, []string{stepEdgeMachine}
	return a
}

// renderedStep is a's render of its step, which the test requires to succeed.
func renderedStep(t *testing.T, a core.Authorization) string {
	t.Helper()
	text, err := a.Render(hubHeader)
	require.NoError(t, err, "the %s render", a.Layout)
	return text
}

// unverifiedRender is a's render of l through the seam that skips the verifier and the render's
// check, which the test requires to succeed.
func unverifiedRender(t *testing.T, a core.Authorization, l natslayout.Layout) string {
	t.Helper()
	text, err := core.UnverifiedRender(a, hubHeader, l)
	require.NoError(t, err, "the unverified %s render", l.Step)
	return text
}

// renderedImport is one import of a rendered account as nats-server reads it: a service or a
// stream, the account it imports from, the exporter's subject, and the subject it arrives on in the
// importing account, the "to" mapping or the subject itself.
type renderedImport struct {
	service       bool
	from, subject string
	local, prefix string
}

// renderedAccount is one account of a rendered accounts block.
type renderedAccount struct {
	jetStream bool
	imports   []renderedImport
	// serviceExports are the account's service exports by subject, each with its response type.
	serviceExports map[string]string
	users          int
}

// renderedAccounts parses text with nats-server's configuration parser and returns each account of
// its accounts block, by name.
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

// requireRenderRefusal requires err to be a core.InputError naming accountLayout that joins the
// verifier's refusals, one of them of rule and subject, and no refusal of the render's own check: so
// the verifier refused the layout the text would be written from.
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

// controlReads are Dispatch's two reads of the control store, written here as literals.
var controlReads = []string{"$JS.API.STREAM.INFO.ENVOY_CONTROL", "$JS.API.STREAM.MSG.GET.ENVOY_CONTROL"}

// With no layout step the render is default-render-main.golden but the barrier deny and Dispatch's
// two reads of the control store: the render of defaultRenderInput differs from that frozen text
// only by the two barrier entries each deny list built on the listener grant holds and by the two
// reads, which end the publish allow list of the user built on natsgrant.Dispatch and no other
// user's. It declares no account and carries no step tag, and no rendered grant takes a
// flow-control entry. no-roll: the render with the two reads and without them carries the same
// pod-template annotations, so the reads roll no pod.
func TestTheDefaultRenderIsMainsButTheBarrierDenyAndDispatchsControlReads(t *testing.T) {
	t.Parallel()
	a := defaultRenderInput(t)
	require.Equal(t, natslayout.StepNone, a.Layout)
	text, err := a.Render(hubHeader)
	require.NoError(t, err)
	main := golden(t, defaultRenderGolden)
	require.NotEqual(t, main, text, "the head renders main's text: the barrier deny is missing")

	barriers := `"` + bus.NotificationsHoldBarrier + `", "` + bus.MailboxHoldBarrier + `"`
	withoutBarriers := strings.ReplaceAll(text, `, "deny": [`+barriers+"]", "")
	withoutBarriers = strings.ReplaceAll(withoutBarriers, "["+barriers+", ", "[")
	withoutBarriers = strings.ReplaceAll(withoutBarriers, ", "+barriers, "")
	reads := `, "` + strings.Join(controlReads, `", "`) + `"]`
	require.Equal(t, 1, strings.Count(withoutBarriers, reads), "the render's lists that end in the two reads")
	requireSameText(t, main, strings.Replace(withoutBarriers, reads, "]", 1))
	users, err := core.ConfUsers([]byte(text))
	require.NoError(t, err)
	for _, u := range users {
		if u.Publish != nil && len(u.Publish.Deny) > 0 {
			require.Subset(t, u.Publish.Deny, []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}, "%s's publish deny lacks a barrier", u.Name)
		}
		for _, read := range controlReads {
			holds := u.Publish != nil && slices.Contains(u.Publish.Allow, read)
			require.Equal(t, u.Name == "example-dispatch", holds, "%s's publish allow holds %s", u.Name, read)
		}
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
		without.Users[at].Publish = &publish
		with, err := core.PodTemplateAnnotations(defaultRenderInput(t))
		require.NoError(t, err)
		bare, err := core.PodTemplateAnnotations(without)
		require.NoError(t, err)
		require.Equal(t, bare, with, "the pod-template annotations with the reads and without them")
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

// requireImportsAreDeclared requires each service import text renders to be l's in the same
// account and order, from the same account, of the same subject, arriving on its LocalSubject: a
// same-name import's own subject, an alias's alias.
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
			require.Equal(t, want.LocalSubject(), got.local, "%s's import of %s arrives on another subject than the declaration's", declared.Name, want.Subject)
		}
	}
}

// Each rendered service import's local subject is the one its declaration names: its own subject
// for a same-name import, its alias for an alias. So the render adds no alias the declaration does
// not hold, and drops none it does: on each step's production render, and on the containment render
// from fixture context-source rows, which hold the epoch consumer's two aliases.
func TestEveryRenderedServiceImportIsSameNameOrADeclaredAlias(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, step)
			requireImportsAreDeclared(t, declaredStep(t, step, productionInputs(t, a.EdgeMachines)), renderedStep(t, a))
		})
	}
	t.Run("context-rows", func(t *testing.T) {
		t.Parallel()
		a := stepRenderInput(t, natslayout.StepContainment)
		text, err := core.RenderStep(a, contextInputs())
		require.NoError(t, err)
		l := declaredStep(t, natslayout.StepContainment, contextInputs())
		requireImportsAreDeclared(t, l, text)
		require.Contains(t, text, `"to": "`+contextInfoRow.Local+`"`, "the epoch consumer's info crosses under no alias")
	})
}

// fixtureFlowControlLayout is a two-account fixture layout: STORE holds the context records and
// exports both flow-control forms to JETSTREAM, which holds a stream and imports them as a listed
// disjoint pair, with the deny every client takes of both forms. It declares every fixture
// context-source row, of which only the two flow-control forms cross.
func fixtureFlowControlLayout() natslayout.Layout {
	first, second := contextFlowFirstRow.Local, contextFlowSecondRow.Local
	rows := contextInputs()
	return natslayout.Layout{
		Step:           natslayout.StepContainment,
		CalloutAccount: natslayout.ClientsAccount,
		Accounts: []natslayout.Account{
			{Name: natslayout.JetStreamAccount, Why: "fixture", JetStream: &natslayout.JetStream{Streams: []string{bus.Stream}}, ServiceImports: []natslayout.ServiceImport{
				{Subject: first, From: natslayout.StoreAccount}, {Subject: second, From: natslayout.StoreAccount},
			}},
			{Name: natslayout.StoreAccount, Why: "fixture", JetStream: &natslayout.JetStream{Streams: []string{"KV_envoy_context_records"}}, ServiceExports: []natslayout.ServiceExport{
				{Subject: first, To: []string{natslayout.JetStreamAccount}}, {Subject: second, To: []string{natslayout.JetStreamAccount}},
			}},
			{Name: natslayout.ClientsAccount, Why: "fixture"},
		},
		Disjoint: []natslayout.DisjointPair{{
			Account: natslayout.JetStreamAccount, First: first, Second: second,
			FirstForm: "$JS.FC.KV_envoy_context_records.*.*", SecondForm: "$JS.FC._.*.KV_envoy_context_records.*.*",
			ClientDeny: natsgrant.FlowControlDenyForms(),
		}},
		ContextSourceServices: rows.ContextSourceServices,
		ContextSourceStreams:  rows.ContextSourceStreams,
	}
}

// No subject a client or the server can publish in an account reaches two of its service imports:
// nats-server v2.15.4 subscribes each service import and delivers a message to every subscription
// that matches it. The render's check counts the declared imports and, in a JetStream-enabled
// account, the server's own $JS.API.> import less the direct gets and pull next requests it drops,
// and passes two overlapping imports only as a disjoint pair the declaration lists with a deny that
// covers every subject both match. It passes each step's production render and the containment
// render from fixture context-source rows; on fixture renders it refuses a same-name CONSUMER.INFO
// import into a JetStream-enabled account (server-import) and refuses the listed flow-control pair
// with its deny removed (deny-open).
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
	t.Run("context-rows", func(t *testing.T) {
		t.Parallel()
		a := stepRenderInput(t, natslayout.StepContainment)
		text, err := core.RenderStep(a, contextInputs())
		require.NoError(t, err)
		l := declaredStep(t, natslayout.StepContainment, contextInputs())
		require.NotEmpty(t, l.Disjoint, "the fixture rows list the flow-control pair")
		require.NoError(t, core.DeliveryRefusal(text, deliveryInputsOf(l)))
	})

	a := stepRenderInput(t, natslayout.StepContainment)
	t.Run("server-import", func(t *testing.T) {
		t.Parallel()
		l := fixtureFlowControlLayout()
		info := contextInfoRow.Subject
		l.Accounts[0].ServiceImports = append(l.Accounts[0].ServiceImports, natslayout.ServiceImport{Subject: info, From: natslayout.StoreAccount})
		l.Accounts[1].ServiceExports = append(l.Accounts[1].ServiceExports, natslayout.ServiceExport{Subject: info, To: []string{natslayout.JetStreamAccount}})
		err := core.DeliveryRefusal(unverifiedRender(t, a, l), deliveryInputsOf(l))
		requireDeliveryFault(t, err, verify.RuleDoubleDelivery, "server-import", natslayout.JetStreamAccount, info)
	})
	t.Run("deny-open", func(t *testing.T) {
		t.Parallel()
		l := fixtureFlowControlLayout()
		text := unverifiedRender(t, a, l)
		l.Disjoint[0].ClientDeny = nil
		err := core.DeliveryRefusal(text, deliveryInputsOf(l))
		requireDeliveryFault(t, err, verify.RuleDisjointPair, "deny-cover", natslayout.JetStreamAccount, contextFlowSecondRow.Local)
	})
}

// staticUserKinds are the reviewed kinds whose operations defaultRenderInput's static users run,
// by the user's name: the listener's own user, a listener's host user and a host's run the
// listener's, the webhook listener's user the webhook listener's, and so on.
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

// mutatedLayoutRow is one mutation of a step's declaration with the fixture context-source rows
// that renderLayout must refuse, naming rule and subject.
type mutatedLayoutRow struct {
	name    string
	step    natslayout.Step
	mutate  func(t *testing.T, l *natslayout.Layout, a *core.Authorization)
	rule    verify.Rule
	subject string
}

// layoutServiceImport adds to's service import of subject from from, under alias unless it is "",
// with from's export of it to to.
func layoutServiceImport(t *testing.T, l *natslayout.Layout, to, from, subject, alias string) {
	t.Helper()
	exporter := layoutAccount(t, l, from)
	if i := slices.IndexFunc(exporter.ServiceExports, func(e natslayout.ServiceExport) bool { return e.Subject == subject }); i >= 0 {
		exporter.ServiceExports[i].To = append(exporter.ServiceExports[i].To, to)
	} else {
		exporter.ServiceExports = append(exporter.ServiceExports, natslayout.ServiceExport{Subject: subject, To: []string{to}})
	}
	importer := layoutAccount(t, l, to)
	importer.ServiceImports = append(importer.ServiceImports, natslayout.ServiceImport{Subject: subject, From: from, Alias: alias})
}

// layoutServiceImportOf is account's service import of subject.
func layoutServiceImportOf(t *testing.T, l *natslayout.Layout, account, subject string) *natslayout.ServiceImport {
	t.Helper()
	a := layoutAccount(t, l, account)
	i := slices.IndexFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == subject })
	require.GreaterOrEqual(t, i, 0, "%s imports no service %s", account, subject)
	return &a.ServiceImports[i]
}

// layoutServiceExportOf is account's service export of subject.
func layoutServiceExportOf(t *testing.T, l *natslayout.Layout, account, subject string) *natslayout.ServiceExport {
	t.Helper()
	a := layoutAccount(t, l, account)
	i := slices.IndexFunc(a.ServiceExports, func(e natslayout.ServiceExport) bool { return e.Subject == subject })
	require.GreaterOrEqual(t, i, 0, "%s exports no service %s", account, subject)
	return &a.ServiceExports[i]
}

func mutatedLayoutRows() []mutatedLayoutRow {
	firstHold, containment := natslayout.StepFirstHold, natslayout.StepContainment
	jetStream, clients, store := natslayout.JetStreamAccount, natslayout.ClientsAccount, natslayout.StoreAccount
	mapped := func(subject string, local natslayout.Local) func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, jetStream, clients, subject, local)
		}
	}
	// dispatchAllows adds subject to the publish allow of the input's Dispatch user, built on
	// natsgrant.Dispatch.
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
		{"map-context-head", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, store, clients, "ordinary.x", natslayout.MapTo("$KV.envoy_context_records.head.c1"))
		}, verify.RuleProtectedStreamImport, "$KV.envoy_context_records.head.c1"},
		{"context-source-subject-to-clients", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, clients, store, contextStreamRow.Subject, natslayout.SameName())
		}, verify.RuleContextSourceCrossing, contextStreamRow.Subject},
		{"context-source-first-flow-control-to-clients", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, store, contextFlowFirstRow.Subject, "")
		}, verify.RuleContextSourceCrossing, contextFlowFirstRow.Subject},
		{"context-source-second-flow-control-to-clients", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, store, contextFlowSecondRow.Subject, "")
		}, verify.RuleContextSourceCrossing, contextFlowSecondRow.Subject},
		{"context-source-info-to-clients", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, store, contextInfoRow.Subject, "")
		}, verify.RuleContextSourceCrossing, contextInfoRow.Subject},
		{"context-source-reset-to-clients", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, store, contextResetRow.Subject, "")
		}, verify.RuleContextSourceCrossing, contextResetRow.Subject},
		{"static-user-in-clickhouse", firstHold, func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			l.Placements = append(l.Placements, natslayout.Placement{Occupant: natslayout.Occupant{Kind: natslayout.KindStatic, User: a.Users[0].Name}, Account: natslayout.ClickHouseAccount})
		}, verify.RuleStaticUserAccount, natslayout.KindStatic + "/example-listener"},
		{"double-delivery-declared", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, jetStream, "$JS.API.STREAM.INFO.*", "")
		}, verify.RuleDoubleDelivery, "$JS.API.STREAM.INFO.*"},
		{"double-delivery-server-import", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, jetStream, store, "$JS.API.STREAM.INFO.KV_envoy_context_records", "")
		}, verify.RuleDoubleDelivery, "$JS.API.STREAM.INFO.KV_envoy_context_records"},
		{"disjoint-forms-intersect", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			l.Disjoint[0].SecondForm = l.Disjoint[0].FirstForm
		}, verify.RuleDisjointPair, contextFlowSecondRow.Local},
		{"disjoint-deny-partial", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			l.Disjoint[0].ClientDeny = []string{"$JS.FC._.*.KV_envoy_context_records.>"}
		}, verify.RuleDisjointPair, contextFlowSecondRow.Local},
		{"disjoint-deny-overlap-only", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			l.Disjoint[0].ClientDeny = []string{"$JS.FC.KV_envoy_context_records.c1.>"}
		}, verify.RuleDisjointPair, contextFlowSecondRow.Local},
		{"disjoint-form-uncovered", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			l.Disjoint[0].FirstForm = "$JS.FC.other.*.*"
		}, verify.RuleDisjointPair, "$JS.FC.other.*.*"},
		{"disjoint-extra-listing", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			pair := l.Disjoint[0]
			pair.Account = clients
			l.Disjoint = append(l.Disjoint, pair)
		}, verify.RuleDisjointPair, contextFlowSecondRow.Local},
		{"same-name-jsapi-into-js-account", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImportOf(t, l, jetStream, contextInfoRow.Subject).Alias = ""
		}, verify.RuleJSAPIAlias, contextInfoRow.Subject},
		{"same-name-reset-into-js-account", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImportOf(t, l, jetStream, contextResetRow.Subject).Alias = ""
		}, verify.RuleDoubleDelivery, contextResetRow.Subject},
		{"alias-under-jsapi", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImportOf(t, l, jetStream, contextInfoRow.Subject).Alias = "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-9"
		}, verify.RuleJSAPIAlias, contextInfoRow.Subject},
		{"alias-reserved-token", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImportOf(t, l, jetStream, contextInfoRow.Subject).Alias = "$JS.ACK.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, verify.RuleJSAPIAlias, contextInfoRow.Subject},
		{"alias-not-js-prefix", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImportOf(t, l, jetStream, contextInfoRow.Subject).Alias = "envoyctx.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"
		}, verify.RuleJSAPIAlias, contextInfoRow.Subject},
		{"alias-names-local-stream", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImportOf(t, l, jetStream, contextInfoRow.Subject).Alias = "$JS.envoyctx.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ctx-epoch-1"
		}, verify.RuleJSAPIAlias, contextInfoRow.Subject},
		{"alias-protected", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImportOf(t, l, jetStream, contextInfoRow.Subject).Alias = "notifications.envoy.authority.cinfo"
		}, verify.RuleJSAPIAlias, contextInfoRow.Subject},
		{"alias-maps-wide", containment, func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			wide := "$JS.API.CONSUMER.INFO.KV_envoy_context_records.*"
			layoutServiceImportOf(t, l, jetStream, contextInfoRow.Subject).Subject = wide
			layoutServiceExportOf(t, l, store, contextInfoRow.Subject).Subject = wide
		}, verify.RuleJSAPIAlias, "$JS.API.CONSUMER.INFO.KV_envoy_context_records.*"},
		{"static-dispatch-direct-get", firstHold, dispatchAllows("$JS.API.DIRECT.GET.ENVOY_CONTROL.>"), verify.RuleControlDirectGet, "$JS.API.DIRECT.GET.ENVOY_CONTROL.>"},
		{"static-dispatch-direct-get-key", firstHold, dispatchAllows(controlKeyGet), verify.RuleControlDirectGet, controlKeyGet},
		{"static-dispatch-direct-get-wildcard", firstHold, dispatchAllows("$JS.API.DIRECT.GET.*.>"), verify.RuleControlDirectGet, "$JS.API.DIRECT.GET.*.>"},
		{"static-dispatch-jsapi", firstHold, dispatchAllows("$JS.API.>"), verify.RuleControlDirectGet, "$JS.API.>"},
	}
}

// renderLayout refuses every layout the verifier refuses, naming the rule and the subject, so no
// refused layout reaches the text a hub applies: each of the verifier's stream-import mutations, a
// mapping by a $N placeholder and by the wildcard function among them; each context-source row
// crossed into CLIENTS rather than Notifications; a static user forced into CLICKHOUSE; a static
// user built on natsgrant.Dispatch whose allow reaches the control store's direct get, by its
// key-wide pattern, a literal key under it, a wildcard over every stream's direct get and the whole
// JetStream API, each of whose refusals is among those returned whatever other rule also refuses
// it; and one mutation for each of the verifier's double-delivery, disjoint-pair and jsapi-alias
// rows. Each refusal is the verifier's, never the render's own check's, so each row shows the
// verifier judges the layout the text is written from; the check's own refusals are
// TestTheRenderCheckRefusesEachDeliveryFault's. Each row mutates the containment cut's or the first
// hold's declaration with the fixture context-source rows, which passes unmutated.
func TestTheRenderRefusesWhatTheVerifierRefuses(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		a := stepRenderInput(t, step)
		_, err := core.RenderLayout(a, declaredStep(t, step, contextInputs()))
		require.NoError(t, err, "the unmutated %s declaration with the fixture rows", step)
	}
	for _, row := range mutatedLayoutRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, row.step)
			l := declaredStep(t, row.step, contextInputs())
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
// topology-rows: a fault of topology's own rows, which only the code writes, planted in topology's
// table and context-source rows (a service row with no local subject, a stream row with no
// subject, a consumer on the presence bucket whose durable is no one subject token), names no input
// at either step: the refusal wraps core.ErrTopologyRows and is no core.InputError.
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
		for _, row := range []struct {
			name  string
			fault func(stores *[]topology.Store, rows *topology.ContextSourceRows)
		}{
			{"service-no-local", func(_ *[]topology.Store, rows *topology.ContextSourceRows) {
				rows.Services = append(rows.Services, topology.ServiceCrossingRow{Subject: "$JS.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1", Response: topology.ResponseSingleton})
			}},
			{"stream-no-subject", func(_ *[]topology.Store, rows *topology.ContextSourceRows) {
				rows.Streams = append(rows.Streams, topology.StreamCrossingRow{})
			}},
			{"reader-durable-dotted", func(stores *[]topology.Store, _ *topology.ContextSourceRows) {
				consumers := []topology.Consumer{{Config: nats.ConsumerConfig{Durable: "a.b"}}}
				*stores = append(*stores, topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.PresenceBucket}, Consumers: consumers})
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				for _, step := range layoutSteps {
					t.Run(string(step), func(t *testing.T) {
						t.Parallel()
						a := stepRenderInput(t, step)
						_, err := core.RenderFrom(a, hubHeader, natslayout.TopologyInputs)
						require.NoError(t, err, "the base must render from topology's rows for the row's refusal to mean anything")
						stores, rows := topology.Declared(), topology.ContextSourceCrossing()
						row.fault(&stores, &rows)
						text, err := core.RenderFrom(a, hubHeader, func(edgeMachines []string) (natslayout.Inputs, error) {
							return natslayout.TopologyInputsOf(stores, rows, edgeMachines)
						})
						require.Empty(t, text, "a refused render wrote a text")
						var named *core.InputError
						if errors.As(err, &named) {
							t.Fatalf("%v names the input %q, which no input caused", err, named.Input)
						}
						require.ErrorIs(t, err, core.ErrTopologyRows)
					})
				}
			})
		}
	})

	t.Run("declaration", func(t *testing.T) {
		t.Parallel()
		t.Run(string(natslayout.StepContainment), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, natslayout.StepContainment)
			in := catchupInputs(t, a.EdgeMachines)
			_, err := core.RenderStep(a, in)
			require.NoError(t, err, "the base's inputs must render for the row's refusal to mean anything")
			const directGet = "$JS.API.DIRECT.GET.ENVOY_CONTROL.notifications.envoy.control.catchup.witness"
			in.CatchupStorageCalls = append(slices.Clone(in.CatchupStorageCalls), natslayout.CatchupStorageCall{Call: directGet, Target: "ENVOY_CONTROL", Response: topology.ResponseSingleton})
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
		a.Layout = step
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

// The containment step renders through the verified path from inputs built from fixture
// context-source rows, through the seam Render calls with TopologyInputs: the verifier passes it
// and the text carries the rows' crossings. refused-row: the same fixture's layout with one
// context-source row's export moved from Notifications to CLIENTS is refused naming
// context-source-crossing, so the verifier judges the very rows the render writes.
func TestTheContainmentRenderPassesItsVerifierWithContextRows(t *testing.T) {
	t.Parallel()
	a := stepRenderInput(t, natslayout.StepContainment)
	text, err := core.RenderStep(a, contextInputs())
	require.NoError(t, err)
	jetStream := renderedAccounts(t, text)[natslayout.JetStreamAccount]
	for _, row := range []natslayout.ContextService{contextInfoRow, contextResetRow, contextFlowFirstRow, contextFlowSecondRow} {
		require.True(t, slices.ContainsFunc(jetStream.imports, func(i renderedImport) bool {
			return i.service && i.subject == row.Subject && i.local == row.Local
		}), "Notifications does not import %s on %s", row.Subject, row.Local)
	}

	t.Run("refused-row", func(t *testing.T) {
		t.Parallel()
		l := declaredStep(t, natslayout.StepContainment, contextInputs())
		jetStream := layoutAccount(t, &l, natslayout.JetStreamAccount)
		jetStream.ServiceImports = slices.DeleteFunc(jetStream.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == contextInfoRow.Subject })
		export := layoutServiceExportOf(t, &l, natslayout.StoreAccount, contextInfoRow.Subject)
		export.To = []string{natslayout.ClientsAccount}
		clients := layoutAccount(t, &l, natslayout.ClientsAccount)
		clients.ServiceImports = append(clients.ServiceImports, natslayout.ServiceImport{Subject: contextInfoRow.Subject, From: natslayout.StoreAccount, Alias: contextInfoRow.Local})
		_, err := core.RenderLayout(a, l)
		requireRenderRefusal(t, err, verify.RuleContextSourceCrossing, contextInfoRow.Subject)
	})

	t.Run("deny-on-the-meet-alone", func(t *testing.T) {
		t.Parallel()
		l := declaredStep(t, natslayout.StepContainment, contextInputs())
		require.Len(t, l.Disjoint, 1)
		meet, ok := natsgrant.SubjectsMeet(l.Disjoint[0].First, l.Disjoint[0].Second)
		require.True(t, ok)
		require.False(t, slices.ContainsFunc([]string{l.Disjoint[0].First, l.Disjoint[0].Second}, func(p string) bool { return server.SubjectMatchesFilter(p, meet) }),
			"a deny of the subjects both imports match covers a whole import")
		l.Disjoint[0].ClientDeny = []string{meet}
		_, err := core.RenderLayout(a, l)
		require.NoError(t, err, "a deny that covers only what both imports match is refused")
	})
}

// The catch-up storage input adds imports to CATCHUP_STORE alone. Rendered through the verified
// path at each step with the fixture calls (catchupInputs) and with none, the verifier passes
// both; in the parsed render with the calls, CATCHUP_STORE imports exactly each call, same-name
// from the account that holds its target's stream, and $JS.API.INFO from JETSTREAM, and each
// call's export carries a stream response for a pull and no response type, nats-server's one
// answer, for every other call; every other account imports the same as in the render with none.
// refused-row: a row of the role service's dead letters, which the family table gives the role
// account alone, is refused by the verifier's classification. control-leader-reads: rows of the
// control store's leader info and stored-message get render at each step, and CATCHUP_STORE
// imports each same-name from the account that holds the store. control-direct-get: at the first
// hold, where no import rule refuses it, a row of the control store's direct get fails the render
// on the declaration's refusal, which names the row, with no refusal of the verifier's.
func TestTheCatchupStorageInputAddsImportsToTheCatchupStoreAlone(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, step)
			in := catchupInputs(t, a.EdgeMachines)
			with, err := core.RenderStep(a, in)
			require.NoError(t, err, "the render with catch-up's storage calls")
			without, err := core.RenderStep(a, productionInputs(t, a.EdgeMachines))
			require.NoError(t, err, "the render with none")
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
				from := holder(catchupStream(c.Target))
				want = append(want, renderedImport{service: true, from: from, subject: c.Call, local: c.Call})
				response := ""
				if c.Response == topology.ResponseStream {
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
		in := catchupInputs(t, a.EdgeMachines)
		in.CatchupStreamSubjects[bus.Stream] = append(in.CatchupStreamSubjects[bus.Stream], roleDeadLetters)
		in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: roleDeadLetters, Target: bus.Stream, Response: topology.ResponseSingleton})
		_, err := core.RenderStep(a, in)
		requireRenderRefusal(t, err, verify.RuleClassification, roleDeadLetters)
	})

	t.Run("control-leader-reads", func(t *testing.T) {
		t.Parallel()
		for step, holder := range map[natslayout.Step]string{natslayout.StepFirstHold: "JETSTREAM", natslayout.StepContainment: "STORE"} {
			a := stepRenderInput(t, step)
			in := catchupInputs(t, a.EdgeMachines)
			for _, read := range controlReads {
				in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: read, Target: "ENVOY_CONTROL", Response: topology.ResponseSingleton})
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
		in := catchupInputs(t, a.EdgeMachines)
		in.CatchupStorageCalls = append(in.CatchupStorageCalls, natslayout.CatchupStorageCall{Call: directGet, Target: "ENVOY_CONTROL", Response: topology.ResponseSingleton})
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
