package core_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

var requiredDenies = []string{
	"notifications.envoy.hold.barrier",
	"notifications.envoy.mailbox.hold.barrier",
	"$JS.FC.KV_envoy_context_records.>",
	"$JS.FC._.*.KV_envoy_context_records.>",
	"notifications.envoy.mailbox.role.0.hold.barrier",
	"notifications.envoy.mailbox.role.1.hold.barrier",
	"notifications.envoy.mailbox.role.2.hold.barrier",
	"notifications.envoy.mailbox.role.3.hold.barrier",
}

func requiredBarriers() []string { return slices.Concat(requiredDenies[:2], requiredDenies[4:]) }

func without(subject string) []string {
	return slices.DeleteFunc(slices.Clone(requiredDenies), func(entry string) bool { return entry == subject })
}

// A user's publish rules admit a required subject when an allow entry, or an empty or absent allow
// list standing for every subject, overlaps it and no deny entry covers it: each row names the
// subjects its rules admit, in RequiredDenySubjects' order.
func TestAdmittedRequiredDenySubjects(t *testing.T) {
	t.Parallel()
	t.Run("subjects", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, requiredDenies, core.RequiredDenySubjects())
		fresh := core.RequiredDenySubjects()
		fresh[0] = "changed"
		require.Equal(t, requiredDenies, core.RequiredDenySubjects(), "RequiredDenySubjects hands out the list it keeps")
	})
	for _, row := range []struct {
		name    string
		publish *core.Rules
		want    []string
	}{
		{"every-deny", &core.Rules{Allow: []string{">"}, Deny: requiredDenies}, nil},
		{"missing-hold-barrier", &core.Rules{Allow: []string{">"}, Deny: without(requiredDenies[0])}, []string{requiredDenies[0]}},
		{"missing-mailbox-barrier", &core.Rules{Allow: []string{">"}, Deny: without(requiredDenies[1])}, []string{requiredDenies[1]}},
		{"missing-first-form-deny", &core.Rules{Allow: []string{">"}, Deny: without(requiredDenies[2])}, []string{requiredDenies[2]}},
		{"missing-second-form-deny", &core.Rules{Allow: []string{">"}, Deny: without(requiredDenies[3])}, []string{requiredDenies[3]}},
		{"missing-role-mail-barrier", &core.Rules{Allow: []string{">"}, Deny: without(requiredDenies[6])}, []string{requiredDenies[6]}},
		{"one-deny-for-each-role-mail-barrier", &core.Rules{Allow: []string{">"}, Deny: append(slices.Clone(requiredDenies[:4]), "notifications.envoy.mailbox.role.*.hold.barrier")}, nil},
		{"partial-first-form-deny", &core.Rules{Allow: []string{">"}, Deny: append(without(requiredDenies[2]), "$JS.FC.KV_envoy_context_records.*")}, []string{requiredDenies[2]}},
		{"allow-overlaps-none", &core.Rules{Allow: []string{"notifications.agent.>", "$JS.FC.KV_envoy_listener.>", "_INBOX.>"}}, nil},
		{"one-consumer-allow", &core.Rules{Allow: []string{"$JS.FC.KV_envoy_context_records.epoch-7.>"}}, []string{requiredDenies[2]}},
		{"notifications-allow", &core.Rules{Allow: []string{"notifications.>"}, Deny: []string{"notifications.dispatch.>"}}, requiredBarriers()},
		{"empty-allow", &core.Rules{}, requiredDenies},
		{"nil-rules", nil, requiredDenies},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.want, core.AdmittedRequiredDenySubjects(row.publish))
		})
	}
}
