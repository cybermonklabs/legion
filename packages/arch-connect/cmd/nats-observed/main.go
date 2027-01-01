// Command nats-observed matches the NATS rows of a generated rows file against the NATS events a
// recorded run saw. The run only confirms rows or shows faults: it never makes a row. For each row
// the run saw it writes the row's id and the evidence (record file, JSON pointer, time); it lists
// the rows the run did not exercise, and the events of Legion's Go programs that no row covers.
//
// Row id: the row object with key "reach" removed from each end of "from" and of "to" when "to" is
// a list, serialised as Python's json.dumps(row, sort_keys=True, separators=(",", ":"),
// ensure_ascii=False) in UTF-8, hashed with SHA-256: "sha256:" + lowercase hex.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

func main() {
	rowsPath := flag.String("rows", "", "generated rows file")
	rowsName := flag.String("rows-name", "", "name of the rows file to write in the output")
	out := flag.String("out", "", "output file")
	flag.Parse()
	if *rowsPath == "" || *out == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: nats-observed -rows FILE -rows-name NAME -out FILE RECORD=NAME...")
		os.Exit(2)
	}
	if err := natsRun(*rowsPath, *rowsName, *out, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type natsRow struct {
	index     int
	id        string
	name      string
	streamDef bool
	from      string
	file      string
	vias      []natsVia
}

type natsVia struct {
	Medium, Store, Name, Role string
}

type natsEvent struct {
	Connection int    `json:"connection"`
	Act        string `json:"act"`
	Subject    string `json:"subject"`
	Count      int    `json:"count"`
	First      string `json:"first"`
	Stream     string `json:"stream"`
	Durable    string `json:"durable"`
	Filter     string `json:"filter"`
	Bucket     string `json:"bucket"`
	Key        string `json:"key"`
}

type natsConnection struct {
	Cid  int    `json:"cid"`
	Name string `json:"name"`
	Cmd  string `json:"cmd"`
}

type natsRecord struct {
	Connections []natsConnection `json:"connections"`
	Events      []natsEvent      `json:"events"`
}

type natsRecordFile struct {
	natsRecord
	Runs []natsRecord `json:"nats_runs"`
}

type natsEvidence struct {
	File    string `json:"file"`
	Pointer string `json:"pointer"`
	Time    string `json:"time"`
	Program string `json:"program"`
	Act     string `json:"act"`
	Subject string `json:"subject"`
}

type natsWant struct {
	medium, role, store, name string
	filter                    bool
}

func natsRun(rowsPath, rowsName, out string, records []string) error {
	raw, err := os.ReadFile(rowsPath)
	if err != nil {
		return err
	}
	rows, generator, err := natsRows(raw)
	if err != nil {
		return err
	}
	seen := map[int][]natsEvidence{}
	type gap struct {
		Program  string         `json:"program"`
		Act      string         `json:"act"`
		Subject  string         `json:"subject"`
		Store    string         `json:"store,omitempty"`
		Count    int            `json:"count"`
		Evidence []natsEvidence `json:"evidence"`
	}
	var gaps []*gap
	gapAt := map[string]*gap{}
	skipped := map[string]int{}
	var recordFiles []map[string]string
	for _, spec := range records {
		path, name, _ := strings.Cut(spec, "=")
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		recordFiles = append(recordFiles, map[string]string{"file": name, "sha256": hex.EncodeToString(sum[:])})
		var file natsRecordFile
		if err := json.Unmarshal(data, &file); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		type run struct {
			pointer string
			rec     natsRecord
		}
		runs := []run{{"", file.natsRecord}}
		if len(file.Runs) > 0 {
			if len(file.Events) > 0 {
				return fmt.Errorf("%s: the file has both top-level events and nats_runs", path)
			}
			runs = nil
			for i, r := range file.Runs {
				runs = append(runs, run{"/nats_runs/" + strconv.Itoa(i), r})
			}
		}
		for _, rn := range runs {
			programs := map[int]string{}
			for _, c := range rn.rec.Connections {
				programs[c.Cid] = natsProgram(c)
			}
			for i, e := range rn.rec.Events {
				program := programs[e.Connection]
				want, protocol, why := natsWants(e)
				if why != "" {
					skipped[why]++
					continue
				}
				if program != "listener" && program != "dispatch" && program != "legiond" {
					skipped["the connection is not one of Legion's Go programs (listener, dispatch, legiond): "+cmpOr(program, "unknown")]++
					continue
				}
				ev := natsEvidence{File: name, Pointer: rn.pointer + "/events/" + strconv.Itoa(i), Time: e.First, Program: program, Act: e.Act, Subject: e.Subject}
				matched := false
				for _, r := range rows {
					if !natsInProgram(r.file, program) || e.Act == "consumer-create" && r.streamDef {
						continue
					}
					if slices.ContainsFunc(r.vias, func(v natsVia) bool { return natsMatches(v, want) }) {
						seen[r.index] = append(seen[r.index], ev)
						matched = true
					}
				}
				if !matched && protocol != "" {
					skipped[protocol]++
					continue
				}
				if !matched {
					first := want[0]
					key := program + "\x00" + e.Act + "\x00" + first.store + "\x00" + first.name
					g := gapAt[key]
					if g == nil {
						g = &gap{Program: program, Act: e.Act, Subject: first.name, Store: first.store}
						gapAt[key] = g
						gaps = append(gaps, g)
					}
					g.Count += max(e.Count, 1)
					if len(g.Evidence) < 5 {
						g.Evidence = append(g.Evidence, ev)
					}
				}
			}
		}
	}
	type seenRow struct {
		ID       string         `json:"id"`
		Name     string         `json:"name"`
		From     string         `json:"from"`
		Events   int            `json:"events"`
		Evidence []natsEvidence `json:"evidence"`
	}
	type plainRow struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		From string `json:"from"`
	}
	var confirmed []seenRow
	var unexercised []plainRow
	for _, r := range rows {
		if ev := seen[r.index]; len(ev) > 0 {
			shown := ev
			if len(shown) > 10 {
				shown = shown[:10]
			}
			confirmed = append(confirmed, seenRow{r.id, r.name, r.from, len(ev), shown})
		} else {
			unexercised = append(unexercised, plainRow{r.id, r.name, r.from})
		}
	}
	doc := map[string]any{
		"format":    "legion-nats-observed/1",
		"rows":      map[string]any{"file": rowsName, "sha256": natsSum(raw), "generator": generator},
		"records":   recordFiles,
		"id":        `sha256 of the row with "reach" removed from each end of "from" (and of "to" when "to" is a list), serialised as Python json.dumps(row, sort_keys=True, separators=(",", ":"), ensure_ascii=False) in UTF-8`,
		"method":    "An event of a listener, Dispatch or legiond connection (program from the connection's binary or name) confirms a NATS row when the row's code can run in that program (for the listener and Dispatch: packages/envoy outside the other commands; for legiond: packages/daemon, packages/envoy/internal and packages/envoy/pkg; never test support or _test files; this is a path rule, not a build closure) and one of its vias has the event's medium and role, the same stream or bucket where both name one, and a name that covers the event's subject (for a subscription event, the filter, taken literally). A consumer being made never confirms a stream definition. A JetStream API call, a pull for a consumer's next messages, a stream message read and a $JS advisory subscription confirm a row whose via names that subject (a request or publish, or for an advisory a subscribe, on core NATS); when no row names it, the event is library protocol and is counted under skipped, as are acks, reply inbox subscriptions and connections of other programs (the nats CLI, the session stand-in, fixtures). A record file holds one run, or several under nats_runs, each with its own connections; an event's pointer names its run. seen_without_row groups the unmatched events by program, act, stream or bucket and subject.",
		"counts":    map[string]int{"confirmed": len(confirmed), "not_exercised": len(unexercised), "seen_without_row": len(gaps)},
		"confirmed": confirmed, "not_exercised": unexercised, "seen_without_row": gaps, "skipped": skipped,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	return os.WriteFile(out, buf.Bytes(), 0o644)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func natsSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func natsRows(raw []byte) ([]natsRow, any, error) {
	var doc struct {
		Generator any               `json:"generator"`
		Rows      []json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	var out []natsRow
	for i, rawRow := range doc.Rows {
		dec := json.NewDecoder(bytes.NewReader(rawRow))
		dec.UseNumber()
		var r map[string]any
		if err := dec.Decode(&r); err != nil {
			return nil, nil, err
		}
		if r["kind"] != "nats" {
			continue
		}
		id, err := natsRowID(r)
		if err != nil {
			return nil, nil, err
		}
		row := natsRow{index: i, id: id, name: fmt.Sprint(r["name"])}
		if j, ok := r["join"].(map[string]any); ok {
			detail, _ := j["detail"].(string)
			api, _, _ := strings.Cut(detail, ";")
			api, _, _ = strings.Cut(api, " ")
			method := api[strings.LastIndex(api, ".")+1:]
			row.streamDef = strings.Contains(method, "Stream") && !strings.Contains(method, "Consumer")
		}
		if from, ok := r["from"].([]any); ok && len(from) > 0 {
			if e, ok := from[0].(map[string]any); ok {
				row.file = fmt.Sprint(e["file"])
				row.from = fmt.Sprintf("%v:%v", e["file"], e["line"])
			}
		}
		vias, _ := r["via"].([]any)
		for _, v := range vias {
			m, _ := v.(map[string]any)
			str := func(k string) string { s, _ := m[k].(string); return s }
			if str("name") == "" {
				continue
			}
			row.vias = append(row.vias, natsVia{str("medium"), str("store"), str("name"), str("role")})
		}
		out = append(out, row)
	}
	return out, doc.Generator, nil
}

func natsRowID(r map[string]any) (string, error) {
	strip := func(v any) {
		ends, ok := v.([]any)
		if !ok {
			return
		}
		for _, e := range ends {
			if m, ok := e.(map[string]any); ok {
				delete(m, "reach")
			}
		}
	}
	strip(r["from"])
	strip(r["to"])
	var b strings.Builder
	if err := natsPyJSON(&b, r); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func natsPyJSON(b *strings.Builder, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return fmt.Errorf("the row holds the non-integer number %s, whose Python spelling this tool does not reproduce", x)
		}
		b.WriteString(string(x))
	case string:
		natsPyString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := natsPyJSON(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			natsPyString(b, k)
			b.WriteByte(':')
			if err := natsPyJSON(b, x[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("unexpected JSON value %T", v)
	}
	return nil
}

func natsPyString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else if r == utf8.RuneError {
				b.WriteRune(r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

func natsProgram(c natsConnection) string {
	bin := ""
	if fields := strings.Fields(c.Cmd); len(fields) > 0 {
		bin = filepath.Base(fields[0])
	}
	switch {
	case bin == "listener" || strings.HasPrefix(c.Name, "envoy-"):
		return "listener"
	case bin == "legiond" || strings.HasPrefix(c.Name, "legion-daemon"):
		return "legiond"
	case bin == "dispatch" || strings.HasPrefix(c.Name, "dispatch"):
		return "dispatch"
	case bin != "":
		return bin
	}
	return c.Name
}

func natsInProgram(file, program string) bool {
	if strings.HasSuffix(file, "_test.go") {
		return false
	}
	for _, dir := range strings.Split(filepath.Dir(file), "/") {
		if strings.HasPrefix(dir, "test") || strings.HasSuffix(dir, "test") || dir == "e2e" {
			return false
		}
	}
	shared := strings.HasPrefix(file, "packages/envoy/internal/") || strings.HasPrefix(file, "packages/envoy/pkg/")
	switch program {
	case "listener", "dispatch":
		if strings.HasPrefix(file, "packages/envoy/cmd/") {
			return strings.HasPrefix(file, "packages/envoy/cmd/"+program+"/")
		}
		return strings.HasPrefix(file, "packages/envoy/")
	case "legiond":
		return strings.HasPrefix(file, "packages/daemon/") || shared
	}
	return false
}

func natsWants(e natsEvent) (wants []natsWant, protocol, why string) {
	kv := func(stream, subject string) (string, string, bool) {
		bucket, ok := strings.CutPrefix(stream, "KV_")
		if !ok {
			return "", "", false
		}
		key, ok := strings.CutPrefix(subject, "$KV."+bucket+".")
		return bucket, key, ok
	}
	api := []natsWant{{medium: "nats", role: "request", name: e.Subject}, {medium: "nats", role: "publish", name: e.Subject}}
	switch e.Act {
	case "publish":
		return []natsWant{{medium: "nats", role: "publish", name: e.Subject}, {medium: "jetstream", role: "publish", name: e.Subject}}, "", ""
	case "request":
		return []natsWant{{medium: "jetstream", role: "publish", name: e.Subject}, {medium: "nats", role: "request", name: e.Subject}}, "", ""
	case "delivered":
		return []natsWant{{medium: "nats", role: "subscribe", name: e.Subject}}, "", ""
	case "delivered-from-consumer":
		if bucket, key, ok := kv(e.Stream, e.Subject); ok {
			return []natsWant{{medium: "nats-kv", role: "watch", store: bucket, name: key}}, "", ""
		}
		return []natsWant{{medium: "jetstream", role: "subscribe", store: e.Stream, name: e.Subject}}, "", ""
	case "consumer-create":
		if bucket, key, ok := kv(e.Stream, e.Filter); ok {
			return []natsWant{{medium: "nats-kv", role: "watch", store: bucket, name: key, filter: true}, {medium: "nats-kv", role: "read", store: bucket, name: key, filter: true}}, "", ""
		}
		if e.Filter == "" {
			return []natsWant{{medium: "jetstream", role: "create", store: e.Stream}, {medium: "jetstream", role: "update", store: e.Stream}}, "", ""
		}
		return []natsWant{{medium: "jetstream", role: "create", store: e.Stream, name: e.Filter, filter: true}, {medium: "jetstream", role: "update", store: e.Stream, name: e.Filter, filter: true}}, "", ""
	case "kv-put":
		return []natsWant{{medium: "nats-kv", role: "write", store: e.Bucket, name: natsKey(e)}}, "", ""
	case "kv-get", "kv-get(stream.msg.get)":
		if natsKey(e) == "" {
			return []natsWant{{medium: "nats-kv", role: "read", store: e.Bucket}}, "", ""
		}
		return []natsWant{{medium: "nats-kv", role: "read", store: e.Bucket, name: natsKey(e)}}, "", ""
	case "js-api", "consume-pull", "stream-msg-get":
		return api, "act " + e.Act + " on a subject no row names (library protocol: JetStream API calls and pulls)", ""
	case "subscribe":
		switch {
		case strings.HasPrefix(e.Subject, "_INBOX."):
			return nil, "", "a reply inbox subscription (library protocol)"
		case strings.HasPrefix(e.Subject, "$JS."):
			return []natsWant{{medium: "nats", role: "subscribe", name: e.Subject, filter: true}}, "a JetStream advisory or API subscription no row names (library protocol)", ""
		case strings.HasPrefix(e.Subject, "$KV."):
			bucket, key, _ := strings.Cut(strings.TrimPrefix(e.Subject, "$KV."), ".")
			return []natsWant{{medium: "nats-kv", role: "watch", store: bucket, name: key, filter: true}}, "", ""
		}
		return []natsWant{{medium: "nats", role: "subscribe", name: e.Subject, filter: true}}, "", ""
	}
	return nil, "", "act " + e.Act + " (library protocol: acks)"
}

func natsKey(e natsEvent) string {
	if e.Key != "" {
		return e.Key
	}
	if key, ok := strings.CutPrefix(e.Subject, "$KV."+e.Bucket+"."); ok {
		return key
	}
	return ""
}

func natsMatches(v natsVia, wants []natsWant) bool {
	for _, w := range wants {
		if v.Medium != w.medium || v.Role != w.role {
			continue
		}
		if w.store != "" && v.Store != "" && v.Store != w.store || v.Medium == "nats-kv" && v.Store != w.store {
			continue
		}
		if w.name == "" || natsCovers(v.Name, w.name) {
			return true
		}
	}
	return false
}

func natsCovers(pattern, subject string) bool {
	p, s := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, t := range p {
		if t == ">" {
			return len(s) > i
		}
		if i >= len(s) || t != "*" && t != s[i] {
			return false
		}
	}
	return len(p) == len(s)
}
