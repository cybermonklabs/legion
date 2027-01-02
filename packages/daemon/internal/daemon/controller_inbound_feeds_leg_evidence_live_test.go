//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// captureControllerFeedLeg writes, at the end of the feed proof, what the leg from Dispatch's
// role send to the controller's model input left behind: the listener's own log, every stream and
// consumer with the messages each holds, the listener's session and role reads, both projects'
// controller and architect transcripts, the Oh My Pi homes' logs, the stand-in's turn bodies and
// Dispatch's feed events and delivery tables. It is evidence capture alone (INFRA-9487 Task E
// scratch): it reads and writes files and changes nothing the proof measures.
func captureControllerFeedLeg(t *testing.T, rigs ...*controllerInboundRig) {
	if len(rigs) == 0 || rigs[0] == nil {
		return
	}
	dir := filepath.Join(rigs[0].evidence, "leg")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Logf("leg evidence: make %s: %v", dir, err)
		return
	}
	note := func(format string, args ...any) { t.Logf("leg evidence: "+format, args...) }
	write := func(name string, body []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			note("write %s: %v", name, err)
		}
	}
	note("writing to %s at %s", dir, time.Now().UTC().Format(time.RFC3339Nano))

	for _, r := range rigs {
		if r != nil && r.listener != nil {
			write("listener.log", []byte(r.listener.Output()))
			note("listener.log: %d bytes", len(r.listener.Output()))
		}
	}

	first := rigs[0]
	for _, path := range []string{"/v1/sessions?include=unresponsive", "/v1/roles", "/v1/interests/", "/healthz", "/readyz"} {
		req, err := http.NewRequest(http.MethodGet, first.listenerURL+path, nil)
		if err != nil {
			continue
		}
		req.Header.Set("Authorization", "Bearer "+first.listenerToken)
		var body []byte
		status := "no answer"
		if response, err := rigListenerClient.Do(req); err != nil {
			body = []byte(err.Error())
		} else {
			body, _ = io.ReadAll(io.LimitReader(response.Body, 8<<20))
			response.Body.Close()
			status = response.Status
		}
		name := "listener-" + strings.NewReplacer("/", "_", "?", "_", "=", "_").Replace(strings.Trim(path, "/")) + ".txt"
		write(name, append([]byte(status+"\n"), body...))
	}

	for _, r := range rigs {
		if r == nil {
			continue
		}
		project := strings.ToLower(r.cfg.Project)
		for role, token := range map[string]claim.Token{"controller": r.controller, "architect": r.architect} {
			held, ok := r.heldClaim(token)
			if !ok || held.SessionFile == "" {
				note("%s %s: no held claim with a session file", project, role)
				continue
			}
			body, err := os.ReadFile(held.SessionFile)
			if err != nil {
				note("%s %s: read %s: %v", project, role, held.SessionFile, err)
				continue
			}
			write(fmt.Sprintf("transcript-%s-%s.jsonl", project, role), body)
			note("%s %s: session %s transcript %s (%d bytes)", project, role, held.Session, held.SessionFile, len(body))
		}
		if r.standin != nil {
			r.standin.mu.Lock()
			bodies := append([]string(nil), r.standin.turnBodies...)
			r.standin.mu.Unlock()
			var out strings.Builder
			for i, body := range bodies {
				tail := body
				if len(tail) > 12<<10 {
					tail = tail[len(tail)-(12<<10):]
				}
				fmt.Fprintf(&out, "=== turn %d (%d bytes), its last %d bytes:\n%s\n", i+1, len(body), len(tail), tail)
			}
			write(fmt.Sprintf("standin-%s.txt", project), []byte(out.String()))
		}
		copyLegHomeLogs(t, r.home, filepath.Join(dir, "omp-home-"+project), note)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dumpLegNATS(ctx, first.nats.js, dir, note)
	if first.scratch != nil {
		dumpLegDispatch(ctx, first.scratch.database, dir, note)
	}
	note("done at %s", time.Now().UTC().Format(time.RFC3339Nano))
}

func copyLegHomeLogs(t *testing.T, home, dest string, note func(string, ...any)) {
	if home == "" {
		return
	}
	var total int64
	copied := 0
	err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "node_modules", ".bun", ".cache", ".npm", "bin":
				return filepath.SkipDir
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".log", ".jsonl", ".json", ".txt", ".ndjson", ".yml", ".yaml":
		default:
			if !strings.Contains(strings.ToLower(path), "log") {
				return nil
			}
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 20<<20 || total+info.Size() > 300<<20 {
			return nil
		}
		rel, err := filepath.Rel(home, path)
		if err != nil {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		target := filepath.Join(dest, rel)
		if os.MkdirAll(filepath.Dir(target), 0o700) != nil || os.WriteFile(target, body, 0o600) != nil {
			return nil
		}
		total += int64(len(body))
		copied++
		return nil
	})
	note("omp home %s: copied %d files, %d bytes to %s (walk error %v)", home, copied, total, dest, err)
}

func dumpLegNATS(ctx context.Context, js jetstream.JetStream, dir string, note func(string, ...any)) {
	if js == nil {
		note("no harness JetStream")
		return
	}
	var streams, consumers strings.Builder
	lister := js.ListStreams(ctx)
	var names []string
	for info := range lister.Info() {
		line, _ := json.Marshal(info)
		streams.Write(line)
		streams.WriteByte('\n')
		names = append(names, info.Config.Name)
	}
	if err := lister.Err(); err != nil {
		note("list streams: %v", err)
	}
	for _, name := range names {
		stream, err := js.Stream(ctx, name)
		if err != nil {
			note("open stream %s: %v", name, err)
			continue
		}
		cl := stream.ListConsumers(ctx)
		for info := range cl.Info() {
			line, _ := json.Marshal(info)
			consumers.Write(line)
			consumers.WriteByte('\n')
		}
		if err := cl.Err(); err != nil {
			note("list consumers of %s: %v", name, err)
		}
		info, err := stream.Info(ctx)
		if err != nil {
			note("stream info %s: %v", name, err)
			continue
		}
		var messages strings.Builder
		from := info.State.FirstSeq
		if info.State.LastSeq > 4000 && from < info.State.LastSeq-4000 {
			from = info.State.LastSeq - 4000
		}
		read, missing := 0, 0
		for seq := from; seq != 0 && seq <= info.State.LastSeq; seq++ {
			msg, err := stream.GetMsg(ctx, seq)
			if err != nil {
				missing++
				continue
			}
			data := msg.Data
			if len(data) > 6<<10 {
				data = data[:6<<10]
			}
			line, _ := json.Marshal(map[string]any{
				"seq": msg.Sequence, "time": msg.Time.UTC().Format(time.RFC3339Nano), "subject": msg.Subject,
				"headers": msg.Header, "bytes": len(msg.Data), "data": string(data),
			})
			messages.Write(line)
			messages.WriteByte('\n')
			read++
		}
		if err := os.WriteFile(filepath.Join(dir, "stream-"+name+".jsonl"), []byte(messages.String()), 0o600); err != nil {
			note("write stream %s: %v", name, err)
		}
		note("stream %s: %d messages read from %d to %d, %d not read", name, read, from, info.State.LastSeq, missing)
	}
	_ = os.WriteFile(filepath.Join(dir, "streams.jsonl"), []byte(streams.String()), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "consumers.jsonl"), []byte(consumers.String()), 0o600)
	note("%d streams, consumers in consumers.jsonl", len(names))
}

func dumpLegDispatch(ctx context.Context, dsn, dir string, note func(string, ...any)) {
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		note("open Dispatch's database: %v", err)
		return
	}
	defer db.Close()
	var out strings.Builder
	query := func(title, sql string, args ...any) {
		fmt.Fprintf(&out, "=== %s\n", title)
		rows, err := db.Query(ctx, sql, args...)
		if err != nil {
			fmt.Fprintf(&out, "error: %v\n", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				fmt.Fprintf(&out, "scan error: %v\n", err)
				return
			}
			if len(line) > 16<<10 {
				line = line[:16<<10]
			}
			out.WriteString(line)
			out.WriteByte('\n')
		}
		if err := rows.Err(); err != nil {
			fmt.Fprintf(&out, "rows error: %v\n", err)
		}
	}
	query("events of the rig's projects and every controller.feed",
		`select to_jsonb(e)::text from events e where e.type = 'controller.feed' or e.project_key in ('FEEDA', 'FEEDB') order by e.id limit 2000`)
	var tables []string
	rows, err := db.Query(ctx, `select table_schema || '.' || table_name from information_schema.tables
		where table_schema not in ('pg_catalog', 'information_schema') and table_type = 'BASE TABLE'
		and table_name ~ '(recipient|outbox|destination|deliver|role|kept|copy|copies|feed|controller|publication|receipt)'
		order by 1`)
	if err != nil {
		fmt.Fprintf(&out, "list tables: %v\n", err)
	} else {
		for rows.Next() {
			var name string
			if rows.Scan(&name) == nil {
				tables = append(tables, name)
			}
		}
		rows.Close()
	}
	for _, table := range tables {
		query("table "+table, fmt.Sprintf(`select to_jsonb(t)::text from %s t limit 300`, table))
	}
	if err := os.WriteFile(filepath.Join(dir, "dispatch-db.txt"), []byte(out.String()), 0o600); err != nil {
		note("write dispatch-db.txt: %v", err)
	}
	note("dispatch-db.txt: %d tables besides events", len(tables))
}
