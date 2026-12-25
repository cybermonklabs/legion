//go:build unix

package fanoutcmd_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/fanoutread"
	"github.com/sjawhar/envoy/infra/fanoutcmd"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestTheCopiedThroughCommandPrintsOneJSONLine(t *testing.T) {
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: "..", Target: "./cmd/envoy-infra"})
	adminSeed, adminPublic := testnats.User(t)
	readerSeed, readerPublic := testnats.User(t)
	deniedSeed, deniedPublic := testnats.User(t)
	const readiness = "$KV.envoy_fanout.readiness"
	const direct = "$JS.API.DIRECT.GET.KV_envoy_fanout."
	reads := []string{direct + readiness, direct + "$KV.envoy_fanout.checkpoint.0", direct + "$KV.envoy_fanout.checkpoint.1", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"}
	permissions := func(subjects []string) string {
		raw, err := json.Marshal(subjects)
		if err != nil {
			t.Fatal(err)
		}
		return `{publish:{allow:` + string(raw) + `},subscribe:{allow:["` + fanoutcmd.InboxPrefix + `.>"]}}`
	}
	server, url := testnats.StartNkeyUsers(t,
		testnats.NkeyUser{Public: adminPublic},
		testnats.NkeyUser{Public: readerPublic, Permissions: permissions(reads)},
		testnats.NkeyUser{Public: deniedPublic, Permissions: permissions(reads[1:])},
	)
	_ = server
	conn, err := testnats.ConnectSeed(t, url, adminSeed, natsgo.Name(t.Name()+"/admin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "KV_envoy_fanout", Subjects: []string{"$KV.envoy_fanout.>"}, Storage: natsgo.MemoryStorage, AllowDirect: true}, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "notifications-current"}}, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	put := func(subject string, data []byte) {
		if _, err := js.Publish(subject, data, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatal(err)
		}
	}
	put(readiness, []byte(`{"service":"envoy-fanout","partitions":2}`))
	count := uint64(2)
	for p := range uint32(2) {
		data, err := listenerwire.EncodeFanout(listenerwire.FanoutCheckpoint{SourceStreamID: "notifications-current", SourceSeq: 10, MailboxStreamID: "mailboxes-current", Partitions: &count})
		if err != nil {
			t.Fatal(err)
		}
		put("$KV.envoy_fanout."+listenerwire.CheckpointKey(p), data)
	}
	seedFile := func(seed, name string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	readerFile, deniedFile := seedFile(readerSeed, "reader.seed"), seedFile(deniedSeed, "denied.seed")
	for _, row := range []struct {
		verb, seq string
		want      bool
	}{
		{"copied-through", "10", true}, {"copied-through", "11", false},
		{"applied-through", "10", true}, {"applied-through", "11", false},
	} {
		t.Run(row.verb+"_"+row.seq, func(t *testing.T) {
			var out, errs bytes.Buffer
			command := exec.CommandContext(testwait.Context(t), binary, "fanout", row.verb, row.seq, "--servers", url, "--seed-file", readerFile)
			command.Stdout, command.Stderr = &out, &errs
			before := time.Now()
			if err := command.Run(); err != nil {
				t.Fatalf("binary: %v, stderr %s", err, errs.String())
			}
			if errs.Len() != 0 {
				t.Fatalf("unexpected stderr: %s", errs.String())
			}
			text, ok := strings.CutSuffix(out.String(), "\n")
			if !ok || strings.Contains(text, "\n") {
				t.Fatalf("stdout %q is not one line", out.String())
			}
			var answer fanoutread.Answer
			decoder := json.NewDecoder(strings.NewReader(text))
			if err := decoder.Decode(&answer); err != nil {
				t.Fatal(err)
			}
			if err := decoder.Decode(new(any)); err != io.EOF {
				t.Fatalf("more than one JSON value: %v", err)
			}
			if answer.Copied != row.want || answer.Partitions != 2 || len(answer.Checkpoints) != 2 || answer.NotificationsID != "notifications-current" || answer.ReadAt.Before(before) {
				t.Fatalf("answer %+v", answer)
			}
			for _, c := range answer.Checkpoints {
				if c.FanoutCheckpoint == nil || c.SourceSeq != 10 || c.Partitions == nil || *c.Partitions != 2 {
					t.Fatalf("checkpoint %+v", c)
				}
			}
		})
	}
	t.Run("held session separates copied-through and applied-through", func(t *testing.T) {
		held := uint64(10)
		data, err := listenerwire.EncodeFanout(listenerwire.FanoutCheckpoint{
			SourceStreamID: "notifications-current", SourceSeq: 10, MailboxStreamID: "mailboxes-current",
			Partitions: &count, LowestHeldStreamID: "notifications-current", LowestHeldSeq: &held,
		})
		if err != nil {
			t.Fatal(err)
		}
		put("$KV.envoy_fanout."+listenerwire.CheckpointKey(1), data)
		for _, row := range []struct {
			verb string
			want bool
		}{{"copied-through", false}, {"applied-through", true}} {
			var out, errs bytes.Buffer
			command := exec.CommandContext(testwait.Context(t), binary, "fanout", row.verb, "10", "--servers", url, "--seed-file", readerFile)
			command.Stdout, command.Stderr = &out, &errs
			if err := command.Run(); err != nil {
				t.Fatalf("%s: %v, stderr %s", row.verb, err, errs.String())
			}
			var answer fanoutread.Answer
			if err := json.Unmarshal(out.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			if answer.Copied != row.want || len(answer.Checkpoints) != 2 || answer.Checkpoints[1].LowestHeldSeq == nil || *answer.Checkpoints[1].LowestHeldSeq != 10 {
				t.Fatalf("%s answer = %+v, want copied=%t and lowest_held_seq=10", row.verb, answer, row.want)
			}
		}
	})
	for _, row := range []struct{ name, seq, file, subject string }{
		{"refused", "10", deniedFile, direct + readiness},
		{"wrong input", "not-a-sequence", readerFile, "sequence"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out, errs bytes.Buffer
			command := exec.CommandContext(testwait.Context(t), binary, "fanout", "copied-through", row.seq, "--servers", url, "--seed-file", row.file)
			command.Stdout, command.Stderr = &out, &errs
			var exit *exec.ExitError
			if err := command.Run(); !errors.As(err, &exit) || !strings.Contains(errs.String(), row.subject) || out.Len() != 0 {
				t.Fatalf("binary: %v stdout %q stderr %q", err, out.String(), errs.String())
			}
		})
	}
}
