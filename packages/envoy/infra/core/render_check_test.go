package core_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/natslayout/verify"
)

type deliveryFaultRow struct {
	name                     string
	layout                   func(t *testing.T, l *natslayout.Layout, a *core.Authorization)
	inputs                   func(in *core.DeliveryInputs)
	rule                     verify.Rule
	clause, account, subject string
}

func deliveryFaultRows() []deliveryFaultRow {
	jetStream, store, clients := natslayout.GlobalAccount, natslayout.StoreAccount, natslayout.ClientsAccount
	second := contextFlowSecondRow.Local
	info, alias := contextInfoRow.Subject, contextInfoRow.Local
	reset, resetAlias := contextResetRow.Subject, contextResetRow.Local
	serviceInto := func(subject, alias string) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, jetStream, store, subject, alias)
		}
	}
	aliased := func(alias string) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return serviceInto(info, alias)
	}
	streamInto := func(to, subject string, local natslayout.Local) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, to, clients, subject, local)
		}
	}
	intoClients := func(subject string) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, clients, store, subject, "")
		}
	}
	sourceInto := func(to string) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, to, store, contextStreamRow.Subject, natslayout.SameName())
		}
	}
	pair := func(change func(d *natslayout.DisjointPair)) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(_ *testing.T, l *natslayout.Layout, _ *core.Authorization) { change(&l.Disjoint[0]) }
	}
	declared := func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
		*l = declaredStep(t, natslayout.StepSession, contextInputs())
		require.NotEmpty(t, l.Disjoint, "the fixture rows list the flow-control pair")
	}
	const (
		authorityPass = "notifications.envoy.authority.pass"
		contextHead   = "$KV.envoy_context_records.head.c1"
		directGet     = "$JS.API.DIRECT.GET.KV_envoy_context_records.$KV.envoy_context_records.c1"
		pullNext      = "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_context_records.ctx-epoch-1"
	)
	rows := []deliveryFaultRow{
		{name: "fixture"},
		{name: "alias-declared", layout: aliased(alias)},
		{name: "direct-get-same-name", layout: serviceInto(directGet, "")},
		{name: "pull-next-same-name", layout: serviceInto(pullNext, "")},

		{"pair-unlisted", pair(func(d *natslayout.DisjointPair) { d.Account = store }), nil, verify.RuleDoubleDelivery, "pair-unlisted", jetStream, second},
		{name: "session-declaration", layout: declared},
		{"session-listing-dropped", func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			declared(t, l, a)
			l.Disjoint = nil
		}, nil, verify.RuleDoubleDelivery, "pair-unlisted", jetStream, second},

		{"listing-elsewhere", func(_ *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			elsewhere := l.Disjoint[0]
			elsewhere.Account = clients
			l.Disjoint = append(l.Disjoint, elsewhere)
		}, nil, verify.RuleDisjointPair, "listing", clients, second},
		{"listing-from-another-account", func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImportOf(t, l, jetStream, contextFlowSecondRow.Subject).From = clients
			from := layoutAccount(t, l, clients)
			from.ServiceExports = append(from.ServiceExports, natslayout.ServiceExport{Subject: contextFlowSecondRow.Subject, To: []string{jetStream}})
		}, nil, verify.RuleDisjointPair, "listing", jetStream, second},
		{"listing-same-import", pair(func(d *natslayout.DisjointPair) { d.First = d.Second }), nil, verify.RuleDisjointPair, "listing", jetStream, second},
		{"listing-not-flow-control", func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			const plain = "ctxfixture.first.>"
			layoutServiceImportOf(t, l, jetStream, contextFlowFirstRow.Subject).Subject = plain
			layoutServiceExportOf(t, l, store, contextFlowFirstRow.Subject).Subject = plain
			l.Disjoint[0].First = plain
		}, nil, verify.RuleDisjointPair, "listing", jetStream, second},
		{"forms-share-a-subject", pair(func(d *natslayout.DisjointPair) { d.SecondForm = d.FirstForm }), nil, verify.RuleDisjointPair, "forms-overlap", jetStream, second},
		{"form-under-both", pair(func(d *natslayout.DisjointPair) {
			d.FirstForm = "$JS.FC.KV_envoy_context_records.*.KV_envoy_context_records.*.*"
		}), nil, verify.RuleDisjointPair, "form-placement", jetStream, "$JS.FC.KV_envoy_context_records.*.KV_envoy_context_records.*.*"},
		{"form-under-neither", pair(func(d *natslayout.DisjointPair) { d.FirstForm = "$JS.FC.other.*.*" }), nil, verify.RuleDisjointPair, "form-placement", jetStream, "$JS.FC.other.*.*"},
		{"deny-narrow", pair(func(d *natslayout.DisjointPair) {
			d.ClientDeny = []string{"$JS.FC.KV_envoy_context_records.c1.>"}
		}), nil, verify.RuleDisjointPair, "deny-cover", jetStream, second},
		{"grant-allows-both", func(_ *testing.T, l *natslayout.Layout, a *core.Authorization) {
			l.CalloutAccount = jetStream
			writer := a.Users[0]
			writer.Publish = &core.Rules{Allow: []string{"$JS.FC.>"}}
			a.Users, a.NoAuthUser = []core.User{writer, authService()}, ""
		}, nil, verify.RuleDisjointPair, "client-grant", jetStream, second},

		{"same-name", aliased(""), nil, verify.RuleJSAPIAlias, "same-name", jetStream, info},
		{"same-name-reset", serviceInto(reset, ""), nil, verify.RuleJSAPIAlias, "same-name", jetStream, reset},
		{"server-import-reset", serviceInto(reset, ""), nil, verify.RuleDoubleDelivery, "server-import", jetStream, reset},
		{"alias-under-api", aliased("$JS.API.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-9"), nil, verify.RuleJSAPIAlias, "alias-under-api", jetStream, info},
		{"alias-no-prefix", aliased("envoyctx.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"), nil, verify.RuleJSAPIAlias, "alias-prefix", jetStream, info},
		{"subject-not-literal", serviceInto("$JS.API.CONSUMER.INFO.KV_envoy_context_records.*", alias), nil, verify.RuleJSAPIAlias, "subject-literal", jetStream, "$JS.API.CONSUMER.INFO.KV_envoy_context_records.*"},
		{"alias-not-literal", aliased("$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.*"), nil, verify.RuleJSAPIAlias, "alias-literal", jetStream, info},
		{"alias-under-another-import", func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			aliased(alias)(t, l, a)
			serviceInto("$JS.envoyctx.API.CONSUMER.INFO.>", "")(t, l, a)
		}, nil, verify.RuleJSAPIAlias, "alias-under-import", jetStream, info},
		{"alias-under-stream-import", func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			aliased(alias)(t, l, a)
			layoutStreamImport(t, l, jetStream, store, "$JS.envoyctx.API.>", natslayout.SameName())
		}, nil, verify.RuleJSAPIAlias, "alias-under-stream", jetStream, info},
		{"alias-in-protected-family", aliased("$JS.CTX.API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"), func(in *core.DeliveryInputs) {
			in.Families = append(in.Families, reviewed.Family{Pattern: "$JS.CTX.API.>"})
		}, verify.RuleJSAPIAlias, "alias-family", jetStream, info},
		{"alias-names-held-stream", aliased("$JS.envoyctx.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ctx-epoch-1"), nil, verify.RuleJSAPIAlias, "alias-names", jetStream, info},
		{"alias-names-held-consumer", aliased("$JS.envoyctx.API.CONSUMER.INFO.KV_envoy_context_records.ctx-held"), func(in *core.DeliveryInputs) {
			in.Consumers[jetStream] = append(in.Consumers[jetStream], "ctx-held")
		}, verify.RuleJSAPIAlias, "alias-names", jetStream, info},

		{"stream-into-family", streamInto(jetStream, authorityPass, natslayout.SameName()), nil, verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-mapped-into-family", streamInto(jetStream, "ordinary.x", natslayout.MapTo(authorityPass)), nil, verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-prefixed-into-family", streamInto(jetStream, "pass", natslayout.WithPrefix("notifications.envoy.authority")), nil, verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-onto-context-keys", streamInto(store, "ordinary.x", natslayout.MapTo(contextHead)), nil, verify.RuleProtectedStreamImport, "context-keys", store, contextHead},
		{"stream-mapping-refused", streamInto(jetStream, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$2.session.>")), nil, verify.RuleImportMapping, "import-mapping", jetStream, "notifications.envoy.$2.session.>"},
		{"service-alias-placeholder", serviceInto("ordinary.*", "ordinary.$1.read"), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.$1.read"},
		{"service-alias-wildcard-function", serviceInto("ordinary.*", "ordinary.{{wildcard(1)}}.read"), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.{{wildcard(1)}}.read"},
		{"service-import-placeholder", serviceInto("ordinary.*.$1", "ordinary.*.*"), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.*.$1"},
		{"service-export-placeholder", serviceInto("ordinary.*.$1", "ordinary.*.*"), nil, verify.RuleNamePlaceholder, "name-placeholder", store, "ordinary.*.$1"},
		{"stream-prefix-placeholder", streamInto(jetStream, "ordinary.*", natslayout.WithPrefix("ordinary.$1")), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.$1"},
		{"stream-import-placeholder", streamInto(jetStream, "ordinary.$1.*", natslayout.WithPrefix("elsewhere")), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.$1.*"},
		{"stream-export-account-hash", streamInto(jetStream, "ordinary.{{account-hash()}}", natslayout.SameName()), nil, verify.RuleNamePlaceholder, "name-placeholder", clients, "ordinary.{{account-hash()}}"},
		{"stream-mapping-filled-at-delivery", streamInto(jetStream, "ordinary.*", natslayout.MapTo("elsewhere.$01")), nil, verify.RuleImportMapping, "import-mapping", jetStream, "elsewhere.$01"},

		{name: "context-source/source-subject/into-notifications", layout: sourceInto(jetStream)},
		{"context-source/source-subject/into-clients", sourceInto(clients), nil, verify.RuleContextSourceCrossing, "context-source", store, contextStreamRow.Subject},
		{"context-source/wider-subject/into-clients", func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, clients, store, "envoyctx.>", natslayout.SameName())
		}, nil, verify.RuleContextSourceCrossing, "context-source", store, "envoyctx.>"},
		{"context-source/any-reset/into-clients", intoClients("$JS.API.CONSUMER.RESET.KV_envoy_context_records.*"), nil, verify.RuleContextSourceCrossing, "context-source", store, "$JS.API.CONSUMER.RESET.KV_envoy_context_records.*"},
		{"context-source/any-info/into-clients", intoClients("$JS.API.CONSUMER.INFO.*.*"), nil, verify.RuleContextSourceCrossing, "context-source", store, "$JS.API.CONSUMER.INFO.*.*"},
		{name: "context-source/info/into-notifications", layout: aliased(alias)},
		{"context-source/info/into-clients", intoClients(info), nil, verify.RuleContextSourceCrossing, "context-source", store, info},
		{name: "context-source/reset/into-notifications", layout: serviceInto(reset, resetAlias)},
		{"context-source/reset/into-clients", intoClients(reset), nil, verify.RuleContextSourceCrossing, "context-source", store, reset},
		{name: "context-source/first-flow-control/into-notifications"},
		{"context-source/first-flow-control/into-clients", intoClients(contextFlowFirstRow.Subject), nil, verify.RuleContextSourceCrossing, "context-source", store, contextFlowFirstRow.Subject},
		{name: "context-source/second-flow-control/into-notifications"},
		{"context-source/second-flow-control/into-clients", intoClients(contextFlowSecondRow.Subject), nil, verify.RuleContextSourceCrossing, "context-source", store, contextFlowSecondRow.Subject},
	}
	for _, token := range []string{"ACK", "FC", "SNAPSHOT", "EVENT"} {
		rows = append(rows, deliveryFaultRow{"alias-reserved-token/" + token, aliased("$JS." + token + ".API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"), nil, verify.RuleJSAPIAlias, "reserved-token", jetStream, info})
	}
	return rows
}

// The render's check reads its own text for the three delivery rules, the protected stream-import
// refusal, the context-source crossing rule and a placeholder in a name, the last two by the
// verifier's own definitions, so it refuses a faulty text whatever the verifier says of the
// declaration: each row renders fixtureFlowControlLayout, changed to hold one fault,
// through the seam that skips the verifier, and the check, with the inputs core.DeliveryInputsOf
// builds from the same layout, must return a refusal of that fault's clause, rule, account and
// subject (a refusal of another clause beside it is allowed). The fixture itself, a context-source
// alias, and a direct get and a pull's next request under their own names pass. Each fixture
// context-source row, a stream's subject, the epoch consumer's CONSUMER.INFO and CONSUMER.RESET and
// both flow-control forms, passes into Notifications and is refused into CLIENTS, naming STORE,
// which exports it. The session step's declaration with the fixture context-source rows passes,
// and is refused without its disjoint listing, its two flow-control imports then overlapping
// unlisted. inputs-from-the-layout: the inputs of the session step with
// fixture context rows hold the streams, a declared durable and the captures of the accounts that
// hold them, the listed pair, the context-source rows' subjects and the reviewed family rows.
func TestTheRenderCheckRefusesEachDeliveryFault(t *testing.T) {
	t.Parallel()
	for _, row := range deliveryFaultRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, natslayout.StepSession)
			l := fixtureFlowControlLayout()
			if row.layout != nil {
				row.layout(t, &l, &a)
			}
			text := unverifiedRender(t, a, l)
			in := deliveryInputsOf(l)
			if row.inputs != nil {
				row.inputs(&in)
			}
			err := core.DeliveryRefusal(text, in)
			if row.clause == "" {
				require.NoError(t, err)
				return
			}
			requireDeliveryFault(t, err, row.rule, row.clause, row.account, row.subject)
		})
	}

	t.Run("inputs-from-the-layout", func(t *testing.T) {
		t.Parallel()
		in := deliveryInputsOf(declaredStep(t, natslayout.StepSession, contextInputs()))
		require.Equal(t, natslayout.StepSession, in.Step)
		require.Len(t, in.Disjoint, 1)
		require.Equal(t, natslayout.GlobalAccount, in.Disjoint[0].Account)
		require.Equal(t, []string{contextFlowFirstRow.Local, contextFlowSecondRow.Local}, []string{in.Disjoint[0].First, in.Disjoint[0].Second})
		require.Contains(t, in.Streams[natslayout.GlobalAccount], "ENVOY_NOTIFICATIONS")
		require.Contains(t, in.Streams[natslayout.StoreAccount], "KV_envoy_context_records")
		require.Contains(t, in.Consumers[natslayout.GlobalAccount], "clickhouse-ci")
		require.Contains(t, in.Captures[natslayout.StoreAccount], "$KV.envoy_context_records.>")
		require.Equal(t, []string{contextInfoRow.Subject, contextResetRow.Subject, contextFlowFirstRow.Subject, contextFlowSecondRow.Subject, contextStreamRow.Subject}, in.Crossing)
		require.Equal(t, reviewed.Families(), in.Families)
	})
}

// The check refuses the text of a step from whose entry of an account that holds stores the line
// jetstream: enabled is gone, $G's among them, and names each store of that account.
func TestTheRenderCheckRefusesAStoreAccountWithoutJetStream(t *testing.T) {
	t.Parallel()
	a := stepRenderInput(t, natslayout.StepSession)
	text := renderedStep(t, a)
	l := declaredStep(t, natslayout.StepSession, productionInputs(t, a.EdgeMachines))
	in := deliveryInputsOf(l)
	require.NoError(t, core.DeliveryRefusal(text, in))
	for _, account := range l.StoreAccounts() {
		t.Run(account.Name, func(t *testing.T) {
			t.Parallel()
			err := core.DeliveryRefusal(withoutJetStream(t, text, account.Name), in)
			for _, stream := range account.JetStream.Streams {
				requireDeliveryFault(t, err, verify.RuleStorePlaced, "store-without-jetstream", account.Name, stream)
			}
		})
	}
}

func passingVerifier(verify.Input) []verify.Refusal { return nil }

// A render whose text holds a fault is refused even when its declaration passed the verifier:
// renderLayout's own steps, with passingVerifier in verify.Check's place (core.JudgedLayout), render
// each row of TestTheRenderCheckRefusesEachDeliveryFault whose check takes its inputs from the
// layout alone. Each faulty row gives no text and an InputError naming accountLayout that joins the
// render's check's refusal of the row's clause, rule, account and subject; each row without a fault
// renders, the session step's declaration with the fixture context-source rows among them.
func TestTheRenderRefusesAFaultyTextTheVerifierPassed(t *testing.T) {
	t.Parallel()
	for _, row := range deliveryFaultRows() {
		if row.inputs != nil {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, natslayout.StepSession)
			l := fixtureFlowControlLayout()
			if row.layout != nil {
				row.layout(t, &l, &a)
			}
			text, err := core.JudgedLayout(a, l, passingVerifier)
			if row.clause == "" {
				require.NoError(t, err)
				require.NotEmpty(t, text)
				return
			}
			require.Empty(t, text, "a refused text rendered")
			var refused *core.InputError
			require.True(t, errors.As(err, &refused), "%v is a core.InputError", err)
			require.Equal(t, "accountLayout", refused.Input)
			requireDeliveryFault(t, err, row.rule, row.clause, row.account, row.subject)
		})
	}
}
