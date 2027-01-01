package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAListOfTheRecordsOfMovesIsRefusedWhereItIsShorterThanItsCount(t *testing.T) {
	t.Parallel()
	const stream, keys = "KV_" + native.TransfersBucket, "$KV." + native.TransfersBucket + "."
	const listed = `"state":{"messages":2,"subjects":{"` + keys + `ses_a":1}},"cluster":{"name":"hub","leader":"one"}`
	for _, row := range []struct {
		name, answer, refusal string
		want                  []string
	}{
		{"as many as it counts", InfoOf(stream, `"total":1,`+listed), "", []string{keys + "ses_a"}},
		{"fewer than it counts", InfoOf(stream, `"total":2,`+listed), "lists 1 of the 2 subjects", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.StartConfig(t, "", nil, true)
			hub, err := testnats.ConnectSeed(t, url, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(hub.Close)
			testnats.RespondOn(t, hub, jsAPI("STREAM.INFO", stream), row.answer)
			client, err := Connect([]string{url})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			for name, api := range map[string]JetStreamAPI{"under its prefix": TransferReads(client), "on its own inbox": TransferReadsOnOwnInbox(client)} {
				got, err := ListSubjects(testwait.Context(t), api, stream, keys+">")
				if (err == nil) != (row.refusal == "") || err != nil && !strings.Contains(err.Error(), row.refusal) {
					t.Errorf("the list %s: %v; want an error that says %q", name, err, row.refusal)
				}
				if !slices.Equal(got, row.want) {
					t.Errorf("the list %s = %q, want %q", name, got, row.want)
				}
			}
		})
	}
}

func TestReadsOfTheRecordsOfMovesRefuseAClientWithoutAConnection(t *testing.T) {
	t.Parallel()
	closed, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	closeClient(t, closed)
	for name, client := range map[string]*Client{"no client": nil, "a client that never connected": {}, "a closed client": closed} {
		for _, api := range []JetStreamAPI{TransferReads(client), TransferReadsOnOwnInbox(client)} {
			if _, err := ListSubjects(testwait.Context(t), api, "KV_"+native.TransfersBucket, "$KV."+native.TransfersBucket+".>"); err == nil {
				t.Errorf("%s: the read of the records answered without an error", name)
			}
		}
	}
}
