package copyrules

import "testing"

func TestPrivateListAcceptsOnlyDispatchStoredForms(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, value, want string
		block                      []byte
	}{
		{name: "committed", subject: "$KV.envoy_private_projects.ACME", value: "1798577000000000 committed"},
		{name: "preparing", subject: "$KV.envoy_private_projects.ACME", value: "1798577000000000 preparing"},
		{name: "synced", subject: "$KV.envoy_private_projects.synced", value: "2026-12-29T20:57:00.123456789Z"},
		{name: "forged-key", subject: "$KV.envoy_private_projects.session.ses_a", value: "1798577000000000 committed", want: "private_list_form"},
		{name: "forged-value", subject: "$KV.envoy_private_projects.ACME", value: `{\"public\":true}`, want: "private_list_form"},
		{name: "zero-revision", subject: "$KV.envoy_private_projects.ACME", value: "0 committed", want: "private_list_form"},
		{name: "negative-revision", subject: "$KV.envoy_private_projects.ACME", value: "-1 committed", want: "private_list_form"},
		{name: "overflow-revision", subject: "$KV.envoy_private_projects.ACME", value: "9223372036854775808 committed", want: "private_list_form"},
		{name: "cancelled-value", subject: "$KV.envoy_private_projects.ACME", value: "123 cancelled", want: "private_list_form"},
		{name: "bad-synced", subject: "$KV.envoy_private_projects.synced", value: "public", want: "private_list_form"},
		{name: "direct-get", subject: "$KV.envoy_private_projects.ACME", value: "123 committed", block: writersBlock("Nats-Stream: KV_envoy_private_projects"), want: "lane_direct_get"},
		{name: "header-smuggling", subject: "$KV.envoy_private_projects.ACME", value: "123 committed", block: []byte("NATS/1.0\r\n\r\nNats-Stream: planted\r\n\r\n"), want: "lane_header_block"},
		{name: "delete", subject: "$KV.envoy_private_projects.ACME", block: writersBlock("KV-Operation: DEL", "Nats-Expected-Last-Subject-Sequence: 3")},
		{name: "delete-with-body", subject: "$KV.envoy_private_projects.ACME", value: "123 committed", block: writersBlock("KV-Operation: DEL"), want: "private_list_form"},
		{name: "direct-get-in-another-case", subject: "$KV.envoy_private_projects.ACME", value: "123 committed", block: writersBlock("nats-stream: KV_envoy_private_projects"), want: "lane_direct_get"},
		{name: "no-header-name", subject: "$KV.envoy_private_projects.ACME", value: "123 committed", block: writersBlock(": x"), want: "lane_header_block"},
		{name: "two-operations", subject: "$KV.envoy_private_projects.ACME", block: writersBlock("KV-Operation: DEL", "KV-Operation: DEL"), want: "private_list_form"},
		{name: "outside-bucket", subject: "$KV.other.ACME", value: "anything"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := PrivateListRefusal(row.subject, row.block, []byte(row.value)); got != row.want {
				t.Fatalf("private-list stored form: got %q, want %q", got, row.want)
			}
		})
	}
}
