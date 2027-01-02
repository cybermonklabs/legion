package core_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout/reviewed"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout/verify"
)

type deliveryFaultRow struct {
	name                     string
	layout                   func(t *testing.T, l *natslayout.Layout, a *core.Authorization)
	rule                     verify.Rule
	clause, account, subject string
}

func deliveryFaultRows() []deliveryFaultRow {
	jetStream, store, clients, serving := natslayout.JetStreamAccount, natslayout.StoreAccount, natslayout.ClientsAccount, natslayout.ServingAccount
	serviceInto := func(subject string) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			layoutServiceImport(t, l, jetStream, store, subject)
		}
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
		return firstHold(func(t *testing.T, l *natslayout.Layout) { layoutServiceImport(t, l, to, from, subject) })
	}
	native := func(change func(*testing.T, *natslayout.Layout)) func(*testing.T, *natslayout.Layout, *core.Authorization) {
		return func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			*a, *l = nativeRenderInput(), declaredStep(t, natslayout.StepNative, productionInputs(t, nil))
			if change != nil {
				change(t, l)
			}
		}
	}
	const (
		authorityPass     = "notifications.envoy.authority.pass"
		directGet         = "$JS.API.DIRECT.GET.KV_envoy_role_outcomes.$KV.envoy_role_outcomes.c1"
		pullNext          = "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_role_outcomes.outcomes-1"
		notificationsInfo = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	)
	return []deliveryFaultRow{
		{name: "fixture"},
		{name: "direct-get-same-name", layout: serviceInto(directGet)},
		{name: "pull-next-same-name", layout: serviceInto(pullNext)},

		{"service-pair", func(t *testing.T, l *natslayout.Layout, a *core.Authorization) {
			serviceInto(outcomesFlowFirst)(t, l, a)
			serviceInto(outcomesFlowSecond)(t, l, a)
		}, verify.RuleDoubleDelivery, "service-pair", jetStream, outcomesFlowSecond},
		{name: "containment/declaration", layout: func(t *testing.T, l *natslayout.Layout, _ *core.Authorization) {
			*l = declaredStep(t, natslayout.StepContainment, edgeInputs())
		}},

		{name: "first-hold/declaration", layout: firstHold(nil)},
		{name: "first-hold/direct-get-same-name", layout: firstHoldInto(jetStream, serving, directGet)},
		{name: "first-hold/pull-next-same-name", layout: firstHoldInto(jetStream, serving, pullNext)},
		{"first-hold/service-pair", firstHoldInto(clients, jetStream, notificationsInfo), verify.RuleDoubleDelivery, "service-pair", clients, notificationsInfo},
		{"first-hold/server-import-reset", firstHoldInto(jetStream, serving, outcomesReset), verify.RuleDoubleDelivery, "server-import", jetStream, outcomesReset},

		{name: "native/declaration", layout: native(nil)},
		{"native/service-pair-from-a-third-account", native(func(t *testing.T, l *natslayout.Layout) {
			layoutServiceImport(t, l, clients, natslayout.MailboxesAccount, natslayout.ReadServiceAnswers)
		}), verify.RuleDoubleDelivery, "service-pair", clients, natslayout.ReadServiceAnswers},

		{"server-import-reset", serviceInto(outcomesReset), verify.RuleDoubleDelivery, "server-import", jetStream, outcomesReset},
		{"server-import-by-wildcard", serviceInto("$JS.>"), verify.RuleDoubleDelivery, "server-import", jetStream, "$JS.>"},

		{"stream-into-family", streamInto(jetStream, authorityPass, natslayout.SameName()), verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-mapped-into-family", streamInto(jetStream, "ordinary.x", natslayout.MapTo(authorityPass)), verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-prefixed-into-family", streamInto(jetStream, "pass", natslayout.WithPrefix("notifications.envoy.authority")), verify.RuleProtectedStreamImport, "stream-family", jetStream, authorityPass},
		{"stream-mapping-refused", streamInto(jetStream, "ordinary.*.>", natslayout.MapTo("notifications.envoy.$2.session.>")), verify.RuleImportMapping, "import-mapping", jetStream, "notifications.envoy.$2.session.>"},
		{"service-import-placeholder", serviceInto("ordinary.*.$1"), verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.*.$1"},
		{"service-export-placeholder", serviceInto("ordinary.*.$1"), verify.RuleNamePlaceholder, "name-placeholder", store, "ordinary.*.$1"},
		{"stream-prefix-placeholder", streamInto(jetStream, "ordinary.*", natslayout.WithPrefix("ordinary.$1")), verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.$1"},
		{"stream-import-placeholder", streamInto(jetStream, "ordinary.$1.*", natslayout.WithPrefix("elsewhere")), verify.RuleNamePlaceholder, "name-placeholder", jetStream, "ordinary.$1.*"},
		{"stream-export-account-hash", streamInto(jetStream, "ordinary.{{account-hash()}}", natslayout.SameName()), verify.RuleNamePlaceholder, "name-placeholder", clients, "ordinary.{{account-hash()}}"},
		{"stream-mapping-filled-at-delivery", streamInto(jetStream, "ordinary.*", natslayout.MapTo("elsewhere.$01")), verify.RuleImportMapping, "import-mapping", jetStream, "elsewhere.$01"},
	}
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
			err := core.DeliveryRefusal(unverifiedRender(t, a, l), deliveryInputsOf(l))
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
		require.Contains(t, in.Captures[natslayout.StoreAccount], "$KV.envoy_role_outcomes.>")
		require.Equal(t, reviewed.Families(), in.Families)
	})
}

func TestTheRenderCheckRefusesAServiceImportUnderAnotherName(t *testing.T) {
	t.Parallel()
	jetStream, store, clients := natslayout.JetStreamAccount, natslayout.StoreAccount, natslayout.ClientsAccount
	const ordinary, directGet = "ordinary.read", "$JS.API.DIRECT.GET.KV_envoy_role_outcomes.$KV.envoy_role_outcomes.c1"
	for _, row := range []struct{ name, account, subject, to string }{
		{"ordinary-service", clients, ordinary, "elsewhere.read"},
		{"direct-get-into-a-jetstream-account", jetStream, directGet, "elsewhere.get"},
		{"its-own-name", clients, ordinary, ordinary},
		{"no-name", clients, ordinary, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := fixtureStoreLayout()
			layoutServiceImport(t, &l, row.account, store, row.subject)
			text, in := unverifiedRender(t, stepRenderInput(t, natslayout.StepContainment), l), deliveryInputsOf(l)
			require.NoError(t, core.DeliveryRefusal(text, in), "the import without a to")
			entry := fmt.Sprintf(`{"service": {"account": %q, "subject": %q}`, store, row.subject)
			require.Equal(t, 1, strings.Count(text, entry+"}"), "the import's entries in the text")
			renamed := strings.Replace(text, entry, entry+fmt.Sprintf(`, "to": %q`, row.to), 1)
			requireDeliveryFault(t, core.DeliveryRefusal(renamed, in), verify.RuleImportMapping, "service-mapping", row.account, row.subject)
		})
	}
	t.Run("a-stream-keeps-its-to", func(t *testing.T) {
		t.Parallel()
		l := fixtureStoreLayout()
		layoutStreamImport(t, &l, jetStream, clients, "ordinary.x", natslayout.MapTo("elsewhere.x"))
		text := unverifiedRender(t, stepRenderInput(t, natslayout.StepContainment), l)
		require.Contains(t, text, `"to": "elsewhere.x"`)
		require.NoError(t, core.DeliveryRefusal(text, deliveryInputsOf(l)))
	})
}

func passingVerifier(verify.Input) []verify.Refusal { return nil }

func TestTheRenderRefusesAFaultyTextTheVerifierPassed(t *testing.T) {
	t.Parallel()
	for _, row := range deliveryFaultRows() {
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
