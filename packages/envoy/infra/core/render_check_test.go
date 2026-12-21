package core_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/natslayout/verify"
)

// deliveryInputsOf are the render's check's inputs for l, built from the verifier's input for l
// as renderLayout builds them.
func deliveryInputsOf(l natslayout.Layout) core.DeliveryInputs {
	return core.DeliveryInputsOf(verify.InputFor(l, nil))
}

// requireDeliveryFault requires err, a refusal of the render's check, to join a core.DeliveryFault
// of clause with rule, account and subject, whose Unwrap gives its verify.Refusal.
func requireDeliveryFault(t *testing.T, err error, rule verify.Rule, clause, account, subject string) {
	t.Helper()
	require.Error(t, err, "the render's check passed")
	joined, ok := err.(interface{ Unwrap() []error })
	require.True(t, ok, "the render's check returned %T, which joins no refusals: %v", err, err)
	var faults []core.DeliveryFault
	for _, member := range joined.Unwrap() {
		var fault core.DeliveryFault
		if errors.As(member, &fault) {
			faults = append(faults, fault)
		}
	}
	i := slices.IndexFunc(faults, func(f core.DeliveryFault) bool {
		return f.Clause == clause && f.Refusal.Rule == rule && f.Refusal.Account == account && f.Refusal.Subject == subject
	})
	require.GreaterOrEqual(t, i, 0, "no %s refusal of clause %s on %s in %s among %+v", rule, clause, subject, account, faults)
	var refusal verify.Refusal
	require.True(t, errors.As(faults[i], &refusal), "%v unwraps to no verify.Refusal", faults[i])
	require.Equal(t, faults[i].Refusal, refusal)
}

// deliveryFaultRow is one change of fixtureFlowControlLayout, its render's authorization and the
// check's inputs, that the render's check must refuse by clause with rule, account and subject,
// or, with no clause, pass.
type deliveryFaultRow struct {
	name                     string
	layout                   func(t *testing.T, l *natslayout.Layout, a *core.Authorization)
	inputs                   func(in *core.DeliveryInputs)
	rule                     verify.Rule
	clause, account, subject string
}

func deliveryFaultRows() []deliveryFaultRow {
	jetStream, store, clients := natslayout.JetStreamAccount, natslayout.StoreAccount, natslayout.ClientsAccount
	second := contextFlowSecondRow.Local
	info, alias := contextInfoRow.Subject, contextInfoRow.Local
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
	pair := func(change func(d *natslayout.DisjointPair)) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(_ *testing.T, l *natslayout.Layout, _ *core.Authorization) { change(&l.Disjoint[0]) }
	}
	const (
		authorityPass = "notifications.envoy.authority.pass"
		contextHead   = "$KV.envoy_context_records.head.c1"
	)
	rows := []deliveryFaultRow{
		{name: "fixture"},
		{name: "alias-declared", layout: aliased(alias)},
		{name: "direct-get-same-name", layout: serviceInto("$JS.API.DIRECT.GET.KV_envoy_context_records.$KV.envoy_context_records.c1", "")},
		{name: "pull-next-same-name", layout: serviceInto("$JS.API.CONSUMER.MSG.NEXT.KV_envoy_context_records.ctx-epoch-1", "")},

		{"pair-unlisted", pair(func(d *natslayout.DisjointPair) { d.Account = store }), nil, verify.RuleDoubleDelivery, "pair-unlisted", jetStream, second},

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
	}
	for _, token := range []string{"ACK", "FC", "SNAPSHOT", "EVENT"} {
		rows = append(rows, deliveryFaultRow{"alias-reserved-token/" + token, aliased("$JS." + token + ".API.CONSUMER.INFO.KV_envoy_context_records.ctx-epoch-1"), nil, verify.RuleJSAPIAlias, "reserved-token", jetStream, info})
	}
	return rows
}

// The render's check carries by itself the three delivery rules and the protected stream-import
// refusal, so it refuses a faulty text whatever the verifier says of the declaration: each row
// renders fixtureFlowControlLayout, changed to hold one fault, through the seam that skips the
// verifier, and the check, with the inputs core.DeliveryInputsOf builds from the same layout, must
// return a refusal of that fault's clause, rule, account and subject (a refusal of another clause
// beside it is allowed). The fixture itself, a context-source alias, and a direct get and a pull's
// next request under their own names pass. inputs-from-the-layout: the inputs of the containment
// step with fixture context rows hold the streams, a declared durable and the captures of the
// accounts that hold them, the listed pair and the reviewed family rows. The first hold's and the
// containment cut's production renders and the containment render from fixture context rows pass.
func TestTheRenderCheckRefusesEachDeliveryFault(t *testing.T) {
	t.Parallel()
	for _, row := range deliveryFaultRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, natslayout.StepContainment)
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
		in := deliveryInputsOf(declaredStep(t, natslayout.StepContainment, contextInputs()))
		require.Equal(t, natslayout.StepContainment, in.Step)
		require.Len(t, in.Disjoint, 1)
		require.Equal(t, natslayout.JetStreamAccount, in.Disjoint[0].Account)
		require.Equal(t, []string{contextFlowFirstRow.Local, contextFlowSecondRow.Local}, []string{in.Disjoint[0].First, in.Disjoint[0].Second})
		require.Contains(t, in.Streams[natslayout.JetStreamAccount], "ENVOY_NOTIFICATIONS")
		require.Contains(t, in.Streams[natslayout.StoreAccount], "KV_envoy_context_records")
		require.Contains(t, in.Consumers[natslayout.StoreAccount], "clickhouse-ci")
		require.Contains(t, in.Captures[natslayout.StoreAccount], "$KV.envoy_context_records.>")
		require.Equal(t, reviewed.Families(), in.Families)
	})

	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, step)
			require.NoError(t, core.DeliveryRefusal(renderedStep(t, a), deliveryInputsOf(declaredStep(t, step, productionInputs(t, a.EdgeMachines)))))
		})
	}
	t.Run("context-rows", func(t *testing.T) {
		t.Parallel()
		a := stepRenderInput(t, natslayout.StepContainment)
		text, err := core.RenderStep(a, contextInputs())
		require.NoError(t, err)
		require.NoError(t, core.DeliveryRefusal(text, deliveryInputsOf(declaredStep(t, natslayout.StepContainment, contextInputs()))))
	})
}
