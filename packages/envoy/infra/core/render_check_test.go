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
	jetStream, store, clients, serving := natslayout.JetStreamAccount, natslayout.StoreAccount, natslayout.ClientsAccount, natslayout.ServingAccount
	serviceInto := func(subject, alias string) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, jetStream, store, subject, alias)
		}
	}
	aliased := func(alias string) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return serviceInto(marksInfo, alias)
	}
	streamInto := func(to, subject string, local natslayout.Local) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutStreamImport(t, l, to, clients, subject, local)
		}
	}
	firstHold := func(change func(*testing.T, *natslayout.Layout)) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			*l = declaredStep(t, natslayout.StepFirstHold, productionInputs(t, a.EdgeMachines))
			if change != nil {
				change(t, l)
			}
		}
	}
	firstHoldInto := func(to, from, subject string) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return firstHold(func(t *testing.T, l *natslayout.Layout) { layoutServiceImport(t, l, to, from, subject, "") })
	}
	const (
		authorityPass     = "notifications.envoy.authority.pass"
		directGet         = "$JS.API.DIRECT.GET.KV_envoy_session_marks.$KV.envoy_session_marks.c1"
		pullNext          = "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_marks.marks-1"
		notificationsInfo = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	)
	rows := []deliveryFaultRow{
		{name: "fixture"},
		{name: "alias-declared", layout: aliased(marksInfoAlias)},
		{name: "direct-get-same-name", layout: serviceInto(directGet, "")},
		{name: "pull-next-same-name", layout: serviceInto(pullNext, "")},

		{"service-pair", func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			serviceInto(marksFlowFirst, "")(t, l, a)
			serviceInto(marksFlowSecond, "")(t, l, a)
		}, nil, verify.RuleDoubleDelivery, "service-pair", jetStream, marksFlowSecond},
		{name: "containment/declaration", layout: func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			*l = declaredStep(t, natslayout.StepContainment, edgeInputs())
		}},

		{name: "first-hold/declaration", layout: firstHold(nil)},
		{name: "first-hold/direct-get-same-name", layout: firstHoldInto(jetStream, serving, directGet)},
		{name: "first-hold/pull-next-same-name", layout: firstHoldInto(jetStream, serving, pullNext)},
		{"first-hold/service-pair", firstHoldInto(clients, jetStream, notificationsInfo), nil, verify.RuleDoubleDelivery, "service-pair", clients, notificationsInfo},
		{"first-hold/server-import-reset", firstHoldInto(jetStream, serving, marksReset), nil, verify.RuleDoubleDelivery, "server-import", jetStream, marksReset},

		{"same-name", aliased(""), nil, verify.RuleJSAPIAlias, "same-name", jetStream, marksInfo},
		{"same-name-reset", serviceInto(marksReset, ""), nil, verify.RuleJSAPIAlias, "same-name", jetStream, marksReset},
		{"server-import-reset", serviceInto(marksReset, ""), nil, verify.RuleDoubleDelivery, "server-import", jetStream, marksReset},
		{"alias-under-api", aliased("$JS.API.API.CONSUMER.INFO.KV_envoy_session_marks.marks-9"), nil, verify.RuleJSAPIAlias, "alias-under-api", jetStream, marksInfo},
		{"alias-no-prefix", aliased("marks.CONSUMER.INFO.KV_envoy_session_marks.marks-1"), nil, verify.RuleJSAPIAlias, "alias-prefix", jetStream, marksInfo},
		{"subject-not-literal", serviceInto("$JS.API.CONSUMER.INFO.KV_envoy_session_marks.*", marksInfoAlias), nil, verify.RuleJSAPIAlias, "subject-literal", jetStream, "$JS.API.CONSUMER.INFO.KV_envoy_session_marks.*"},
		{"alias-not-literal", aliased("$JS.marks.API.CONSUMER.INFO.KV_envoy_session_marks.*"), nil, verify.RuleJSAPIAlias, "alias-literal", jetStream, marksInfo},
		{"alias-under-another-import", func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			aliased(marksInfoAlias)(t, l, a)
			serviceInto("$JS.marks.API.CONSUMER.INFO.>", "")(t, l, a)
		}, nil, verify.RuleJSAPIAlias, "alias-under-import", jetStream, marksInfo},
		{"alias-under-stream-import", func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			aliased(marksInfoAlias)(t, l, a)
			layoutStreamImport(t, l, jetStream, store, "$JS.marks.API.>", natslayout.SameName())
		}, nil, verify.RuleJSAPIAlias, "alias-under-stream", jetStream, marksInfo},
		{"alias-in-protected-family", aliased(marksInfoAlias), func(in *core.DeliveryInputs) {
			in.Families = append(in.Families, reviewed.Family{Pattern: "$JS.marks.API.>"})
		}, verify.RuleJSAPIAlias, "alias-family", jetStream, marksInfo},
		{"alias-names-held-stream", aliased("$JS.marks.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.marks-1"), nil, verify.RuleJSAPIAlias, "alias-names", jetStream, marksInfo},
		{"alias-names-held-consumer", aliased("$JS.marks.API.CONSUMER.INFO.KV_envoy_session_marks.marks-held"), func(in *core.DeliveryInputs) {
			in.Consumers[jetStream] = append(in.Consumers[jetStream], "marks-held")
		}, verify.RuleJSAPIAlias, "alias-names", jetStream, marksInfo},

		{"stream-into-family", streamInto(jetStream, authorityPass, natslayout.SameName()), nil, verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-mapped-into-family", streamInto(jetStream, "ordinary.x", natslayout.MapTo(authorityPass)), nil, verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-prefixed-into-family", streamInto(jetStream, "pass", natslayout.WithPrefix("notifications.envoy.authority")), nil, verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-mapping-refused", streamInto(jetStream, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$2.session.>")), nil, verify.RuleImportMapping, "import-mapping", jetStream, "notifications.envoy.$2.session.>"},
		{"service-alias-placeholder", serviceInto("ordinary.*", "ordinary.$1.read"), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.$1.read"},
		{"service-alias-wildcard-function", serviceInto("ordinary.*", "ordinary.{{wildcard(1)}}.read"), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.{{wildcard(1)}}.read"},
		{"service-import-placeholder", serviceInto("ordinary.*.$1", "ordinary.*.*"), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.*.$1"},
		{"service-export-placeholder", serviceInto("ordinary.*.$1", "ordinary.*.*"), nil, verify.RuleNamePlaceholder, "name-placeholder", store, "ordinary.*.$1"},
		{"stream-prefix-placeholder", streamInto(jetStream, "ordinary.*", natslayout.WithPrefix("ordinary.$1")), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.$1"},
		{"stream-import-placeholder", streamInto(jetStream, "ordinary.$1.*", natslayout.WithPrefix("elsewhere")), nil, verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.$1.*"},
		{"stream-export-account-hash", streamInto(jetStream, "ordinary.{{account-hash()}}", natslayout.SameName()), nil, verify.RuleNamePlaceholder, "name-placeholder", clients, "ordinary.{{account-hash()}}"},
		{"stream-mapping-filled-at-delivery", streamInto(jetStream, "ordinary.*", natslayout.MapTo("elsewhere.$01")), nil, verify.RuleImportMapping, "import-mapping", jetStream, "elsewhere.$01"},
	}
	for _, token := range []string{"ACK", "FC", "SNAPSHOT", "EVENT"} {
		rows = append(rows, deliveryFaultRow{"alias-reserved-token/" + token, aliased("$JS." + token + ".API.CONSUMER.INFO.KV_envoy_session_marks.marks-1"), nil, verify.RuleJSAPIAlias, "reserved-token", jetStream, marksInfo})
	}
	return rows
}

func TestTheRenderCheckRefusesEachDeliveryFault(t *testing.T) {
	t.Parallel()
	for _, row := range deliveryFaultRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, natslayout.StepContainment)
			l := fixtureStoreLayout()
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
		in := deliveryInputsOf(declaredStep(t, natslayout.StepContainment, edgeInputs()))
		require.Equal(t, natslayout.StepContainment, in.Step)
		require.Contains(t, in.Streams[natslayout.JetStreamAccount], "ENVOY_NOTIFICATIONS")
		require.Contains(t, in.Streams[natslayout.StoreAccount], marksStream)
		require.Contains(t, in.Consumers[natslayout.StoreAccount], "clickhouse-ci")
		require.Contains(t, in.Captures[natslayout.StoreAccount], "$KV.envoy_session_marks.>")
		require.Equal(t, reviewed.Families(), in.Families)
	})
}

func passingVerifier(verify.Input) []verify.Refusal { return nil }

func TestTheRenderRefusesAFaultyTextTheVerifierPassed(t *testing.T) {
	t.Parallel()
	for _, row := range deliveryFaultRows() {
		if row.inputs != nil {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := stepRenderInput(t, natslayout.StepContainment)
			l := fixtureStoreLayout()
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
