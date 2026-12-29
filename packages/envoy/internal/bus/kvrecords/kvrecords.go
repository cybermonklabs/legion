package kvrecords

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/signedrecord"
)

const Format = "envoy-kv-records-v1"

const (
	RecordsFile   = "records.jsonl"
	ManifestFile  = "manifest.json"
	SumsFile      = "SHA256SUMS"
	SignatureFile = "manifest.sig"
)

const noMessageFound = 10037

const (
	maxPasses  = 10
	maxCatchUp = 30 * time.Second
)

var walkClock = clock.Real()

const (
	SentinelKey          = "envoy.bucket"
	HoldBarrierKeyPrefix = "hold.barrier."
	DurableKeyPrefix     = "durable."
)

func ForRestore(records []Record, skip []string) ([]Record, error) {
	var restore []Record
	for _, record := range records {
		switch {
		case slices.Contains(skip, record.Key):
			continue
		case record.Key == SentinelKey || strings.HasPrefix(record.Key, HoldBarrierKeyPrefix):
			continue
		case strings.HasPrefix(record.Key, DurableKeyPrefix) || !strings.Contains(record.Key, "."):
			record.Headers = restorable(record.Headers)
			restore = append(restore, record)
		default:
			return nil, fmt.Errorf("kvrecords: sequence %d holds the key %q, a dotted key this format does not know; a restore neither writes nor skips it unless its caller names it to skip",
				record.Seq, record.Key)
		}
	}
	return restore, nil
}

func restorable(headers Headers) Headers {
	kept := Headers{}
	for _, header := range headers {
		name := strings.ToLower(header.Name)
		if strings.HasPrefix(name, "nats-expected-") || name == "nats-msg-id" || strings.HasPrefix(name, "nats-batch-") {
			continue
		}
		kept = append(kept, header)
	}
	return kept
}

const requestTimeout = 10 * time.Second

const timeLayout = "2006-01-02T15:04:05.000000000Z07:00"

type Manifest struct {
	Format         string           `json:"format"`
	Bucket         string           `json:"bucket"`
	Stream         string           `json:"stream"`
	TakenAt        time.Time        `json:"taken_at"`
	FirstSeq       uint64           `json:"first_seq"`
	LastSeq        uint64           `json:"last_seq"`
	Records        int              `json:"records"`
	RecordsSHA256  string           `json:"records_sha256"`
	Foreign        []ForeignMessage `json:"foreign"`
	ManifestSHA256 string           `json:"-"`
}

type ForeignMessage struct {
	Seq     uint64 `json:"seq"`
	Subject string `json:"subject"`
}

type Header struct {
	Name   string
	Values []string
}

type Headers []Header

type Record struct {
	Seq          uint64
	Subject, Key string
	Time         time.Time
	Headers      Headers
	Data         []byte
}

type line struct {
	Seq     uint64  `json:"seq"`
	Subject string  `json:"subject"`
	Key     string  `json:"key"`
	Time    string  `json:"time"`
	Headers Headers `json:"headers"`
	Data    string  `json:"data"`
}

func encodeLine(record Record) ([]byte, error) {
	headers := record.Headers
	if headers == nil {
		headers = Headers{}
	}
	return json.Marshal(line{
		Seq: record.Seq, Subject: record.Subject, Key: record.Key, Time: record.Time.UTC().Format(timeLayout),
		Headers: headers, Data: base64.StdEncoding.EncodeToString(record.Data),
	})
}

var lineFields = []string{"seq", "subject", "key", "time", "headers", "data"}

func decodeLine(raw []byte) (Record, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Record{}, fmt.Errorf("it %s", jsonFault(err))
	}
	for _, name := range lineFields {
		if value, ok := fields[name]; !ok || string(value) == "null" {
			return Record{}, fmt.Errorf("it holds no %q", name)
		}
	}
	var entry line
	if err := json.Unmarshal(raw, &entry); err != nil {
		if errors.Is(err, errBadHeaders) {
			return Record{}, err
		}
		return Record{}, fmt.Errorf("it %s", jsonFault(err))
	}
	stored, err := time.Parse(time.RFC3339Nano, entry.Time)
	if err != nil {
		return Record{}, fmt.Errorf("its %q is not an RFC 3339 time", "time")
	}
	payload, err := base64.StdEncoding.DecodeString(entry.Data)
	if err != nil {
		return Record{}, fmt.Errorf("its %q is not base64: %w", "data", err)
	}
	return Record{Seq: entry.Seq, Subject: entry.Subject, Key: entry.Key, Time: stored, Headers: entry.Headers, Data: payload}, nil
}

func jsonFault(err error) string {
	var syntax *json.SyntaxError
	var typed *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Sprintf("is not JSON: a syntax error at byte %d", syntax.Offset)
	case errors.As(err, &typed) && typed.Field != "":
		return fmt.Sprintf("holds a %q that does not decode to Go %s", typed.Field, typed.Type)
	case errors.As(err, &typed):
		return "is not a JSON object"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "is not JSON: it ends early"
	}
	return "does not decode as JSON"
}

var errBadHeaders = errors.New(`its "headers" do not decode`)

func (h Headers) MarshalJSON() ([]byte, error) {
	out := []byte{'{'}
	for index, header := range h {
		name, err := json.Marshal(header.Name)
		if err != nil {
			return nil, err
		}
		values, err := json.Marshal(header.Values)
		if err != nil {
			return nil, err
		}
		if index > 0 {
			out = append(out, ',')
		}
		out = append(append(append(out, name...), ':'), values...)
	}
	return append(out, '}'), nil
}

func (h *Headers) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return fmt.Errorf("%w: they are not a JSON object", errBadHeaders)
	}
	headers := Headers{}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("%w: they are not a JSON object of names to lists of strings", errBadHeaders)
		}
		name, _ := token.(string)
		if seen[name] {
			return fmt.Errorf("%w: the header %q is given twice", errBadHeaders, name)
		}
		seen[name] = true
		var values []string
		if err := decoder.Decode(&values); err != nil {
			return fmt.Errorf("%w: the header %q's values are not a list of strings", errBadHeaders, name)
		}
		headers = append(headers, Header{Name: name, Values: values})
	}
	if _, err := decoder.Token(); err != nil {
		return fmt.Errorf("%w: they are not a JSON object of names to lists of strings", errBadHeaders)
	}
	*h = headers
	return nil
}

func (h Headers) Block() []byte {
	if len(h) == 0 {
		return nil
	}
	var out bytes.Buffer
	out.WriteString("NATS/1.0\r\n")
	for _, header := range h {
		for _, value := range header.Values {
			fmt.Fprintf(&out, "%s: %s\r\n", header.Name, value)
		}
	}
	out.WriteString("\r\n")
	return out.Bytes()
}

func parseBlock(block []byte) (Headers, error) {
	headers := Headers{}
	if len(block) == 0 {
		return headers, nil
	}
	lines := strings.Split(string(block), "\r\n")
	if !strings.HasPrefix(lines[0], "NATS/1.0") {
		return nil, errors.New("the header block opens with no NATS/1.0 version line")
	}
	index := map[string]int{}
	for number, line := range lines[1:] {
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || name == "" {
			return nil, fmt.Errorf("the header block's line %d holds no header name", number+2)
		}
		value = strings.TrimSpace(value)
		if at, seen := index[name]; seen {
			headers[at].Values = append(headers[at].Values, value)
			continue
		}
		index[name] = len(headers)
		headers = append(headers, Header{Name: name, Values: []string{value}})
	}
	return headers, nil
}

type apiError struct {
	Code        int    `json:"code"`
	ErrCode     int    `json:"err_code"`
	Description string `json:"description"`
}

func request(ctx context.Context, nc *nats.Conn, subject string, body []byte, out any) (*apiError, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	msg, err := bus.RequestConfirmedOnConn(ctx, nc, subject, body)
	if err != nil {
		return nil, fmt.Errorf("kvrecords: %s: %w", subject, err)
	}
	var answer struct {
		Error *apiError `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return nil, fmt.Errorf("kvrecords: %s's answer %s", subject, jsonFault(err))
	}
	if answer.Error != nil {
		return answer.Error, nil
	}
	if err := json.Unmarshal(msg.Data, out); err != nil {
		return nil, fmt.Errorf("kvrecords: %s's answer %s", subject, jsonFault(err))
	}
	return nil, nil
}

type streamInfo struct {
	first, last uint64
	created     time.Time
}

func streamState(ctx context.Context, nc *nats.Conn, stream string) (streamInfo, error) {
	var info struct {
		Created time.Time `json:"created"`
		State   struct {
			FirstSeq uint64 `json:"first_seq"`
			LastSeq  uint64 `json:"last_seq"`
		} `json:"state"`
	}
	refused, err := request(ctx, nc, "$JS.API.STREAM.INFO."+stream, nil, &info)
	if err != nil {
		return streamInfo{}, err
	}
	if refused != nil {
		return streamInfo{}, fmt.Errorf("kvrecords: the info of %s: %d %s", stream, refused.ErrCode, refused.Description)
	}
	return streamInfo{first: info.State.FirstSeq, last: info.State.LastSeq, created: info.Created}, nil
}

func Write(ctx context.Context, nc *nats.Conn, bucket, dir string, key ed25519.PrivateKey) (Manifest, error) {
	if len(key) != ed25519.PrivateKeySize {
		return Manifest{}, fmt.Errorf("kvrecords: the signing key holds %d bytes, not an Ed25519 private key's %d", len(key), ed25519.PrivateKeySize)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		return Manifest{}, fmt.Errorf("kvrecords: %s exists already, or cannot be read (%v); a copy is written into a new directory", dir, err)
	}
	stream := "KV_" + bucket
	info, err := streamState(ctx, nc, stream)
	if err != nil {
		return Manifest{}, err
	}
	manifest := Manifest{Format: Format, Bucket: bucket, Stream: stream, TakenAt: time.Now().UTC(), FirstSeq: info.first, LastSeq: info.last,
		Foreign: []ForeignMessage{}}
	records, err := walk(ctx, nc, &manifest, info.created)
	if err != nil {
		return Manifest{}, err
	}
	recordsSum := sha256.Sum256(records)
	manifest.RecordsSHA256 = hex.EncodeToString(recordsSum[:])
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Manifest{}, err
	}
	manifestJSON = append(manifestJSON, '\n')
	manifestSum := sha256.Sum256(manifestJSON)
	manifest.ManifestSHA256 = hex.EncodeToString(manifestSum[:])
	sums := fmt.Sprintf("%s  %s\n%s  %s\n", manifest.ManifestSHA256, ManifestFile, manifest.RecordsSHA256, RecordsFile)
	sig, err := signedrecord.Sign(key, signedrecord.RecordsManifest(manifestJSON))
	if err != nil {
		return Manifest{}, fmt.Errorf("kvrecords: sign the manifest: %w", err)
	}

	staging, err := os.MkdirTemp(filepath.Dir(dir), ".kvrecords-")
	if err != nil {
		return Manifest{}, fmt.Errorf("kvrecords: stage the copy beside %s: %w", dir, err)
	}
	defer func() { _ = os.RemoveAll(staging) }()
	for _, file := range []struct {
		name string
		data []byte
	}{{RecordsFile, records}, {ManifestFile, manifestJSON}, {SumsFile, []byte(sums)}, {SignatureFile, []byte(sig + "\n")}} {
		if err := os.WriteFile(filepath.Join(staging, file.name), file.data, 0o600); err != nil {
			return Manifest{}, fmt.Errorf("kvrecords: write %s: %w", file.name, err)
		}
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		return Manifest{}, fmt.Errorf("kvrecords: %s appeared while the copy was taken", dir)
	}
	if err := os.Rename(staging, dir); err != nil {
		return Manifest{}, fmt.Errorf("kvrecords: move the copy to %s: %w", dir, err)
	}
	return manifest, nil
}

func walk(ctx context.Context, nc *nats.Conn, manifest *Manifest, created time.Time) ([]byte, error) {
	stream := manifest.Stream
	prefix := "$KV." + manifest.Bucket + "."
	var records bytes.Buffer
	next := max(manifest.FirstSeq, 1)
	var caughtUp time.Time
	for pass := 1; ; pass++ {
		for ; next <= manifest.LastSeq; next++ {
			body, _ := json.Marshal(map[string]uint64{"seq": next})
			var got struct {
				Message struct {
					Subject string    `json:"subject"`
					Seq     uint64    `json:"seq"`
					Header  []byte    `json:"hdrs"`
					Data    []byte    `json:"data"`
					Time    time.Time `json:"time"`
				} `json:"message"`
			}
			refused, err := request(ctx, nc, "$JS.API.STREAM.MSG.GET."+stream, body, &got)
			if err != nil {
				return nil, err
			}
			if refused != nil {
				if refused.ErrCode == noMessageFound {
					continue
				}
				return nil, fmt.Errorf("kvrecords: %s sequence %d: %d %s", stream, next, refused.ErrCode, refused.Description)
			}
			message := got.Message
			if message.Seq != next {
				return nil, fmt.Errorf("kvrecords: %s sequence %d answered sequence %d", stream, next, message.Seq)
			}
			key, ok := strings.CutPrefix(message.Subject, prefix)
			if !ok || key == "" {
				manifest.Foreign = append(manifest.Foreign, ForeignMessage{Seq: next, Subject: message.Subject})
				continue
			}
			headers, err := parseBlock(message.Header)
			if err != nil {
				return nil, fmt.Errorf("kvrecords: %s sequence %d: %w", stream, next, err)
			}
			encoded, err := encodeLine(Record{Seq: next, Subject: message.Subject, Key: key, Time: message.Time, Headers: headers, Data: message.Data})
			if err != nil {
				return nil, fmt.Errorf("kvrecords: %s sequence %d: %w", stream, next, err)
			}
			records.Write(encoded)
			records.WriteByte('\n')
			manifest.Records++
		}
		info, err := streamState(ctx, nc, stream)
		if err != nil {
			return nil, err
		}
		last := info.last
		switch {
		case !info.created.Equal(created):
			return nil, fmt.Errorf("kvrecords: %s was made again during the walk: its info names a stream made at %s, not the one made at %s that the walk began on",
				stream, info.created.UTC().Format(time.RFC3339Nano), created.UTC().Format(time.RFC3339Nano))
		case last < manifest.LastSeq:
			return nil, fmt.Errorf("kvrecords: %s's last_seq fell from %d to %d during the walk: the stream was made again or lost messages, so the walk is of no one stream",
				stream, manifest.LastSeq, last)
		case last == manifest.LastSeq:
			return records.Bytes(), nil
		}
		if pass == 1 {
			caughtUp = walkClock.Now()
		}
		if pass >= maxPasses {
			return nil, fmt.Errorf("kvrecords: %s's last_seq still moved after %d passes, the walk's bound (from %d to %d): the bucket is written faster than it is walked",
				stream, maxPasses, manifest.LastSeq, last)
		}
		if spent := walkClock.Now().Sub(caughtUp); spent > maxCatchUp {
			return nil, fmt.Errorf("kvrecords: %s's last_seq still moved after %s of passes past the first, the walk's bound of %s (from %d to %d): the bucket is written faster than it is walked",
				stream, spent.Round(time.Second), maxCatchUp, manifest.LastSeq, last)
		}
		manifest.LastSeq = last
	}
}

func Read(dir, bucket string, keys []ed25519.PublicKey, manifestSHA256 string) (Manifest, []Record, error) {
	files := map[string][]byte{}
	for _, name := range []string{SumsFile, ManifestFile, RecordsFile, SignatureFile} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return Manifest{}, nil, fmt.Errorf("kvrecords: read %s: %w", name, err)
		}
		files[name] = data
	}
	if err := checkSums(files); err != nil {
		return Manifest{}, nil, err
	}
	manifestSum := sha256.Sum256(files[ManifestFile])
	switch {
	case manifestSHA256 == "":
		return Manifest{}, nil, fmt.Errorf("kvrecords: the caller names no %s SHA-256, so no copy is the one it means", ManifestFile)
	case hex.EncodeToString(manifestSum[:]) != manifestSHA256:
		return Manifest{}, nil, fmt.Errorf("kvrecords: %s is not the copy the caller names: its SHA-256 is not the one recorded, as an older copy's is not", ManifestFile)
	}
	sig := strings.TrimSuffix(string(files[SignatureFile]), "\n")
	if err := signedrecord.Verify(keys, sig, signedrecord.RecordsManifest(files[ManifestFile])); err != nil {
		return Manifest{}, nil, fmt.Errorf("kvrecords: %s does not verify %s with any of the %d operator keys: %w", SignatureFile, ManifestFile, len(keys), err)
	}
	var manifest Manifest
	if err := json.Unmarshal(files[ManifestFile], &manifest); err != nil {
		return Manifest{}, nil, fmt.Errorf("kvrecords: %s %s", ManifestFile, jsonFault(err))
	}
	manifest.ManifestSHA256 = manifestSHA256
	if manifest.Format != Format {
		return Manifest{}, nil, fmt.Errorf("kvrecords: %s names a format other than %q", ManifestFile, Format)
	}
	if manifest.Bucket != bucket {
		return Manifest{}, nil, fmt.Errorf("kvrecords: %s is a copy of another bucket than %q", ManifestFile, bucket)
	}
	if manifest.Stream != "KV_"+manifest.Bucket {
		return Manifest{}, nil, fmt.Errorf("kvrecords: %s names a stream other than its bucket's, KV_<bucket>", ManifestFile)
	}
	recordsSum := sha256.Sum256(files[RecordsFile])
	if hex.EncodeToString(recordsSum[:]) != manifest.RecordsSHA256 {
		return Manifest{}, nil, fmt.Errorf("kvrecords: %s gives a records_sha256 that is not %s's sum", ManifestFile, RecordsFile)
	}
	records, err := readRecords(files[RecordsFile], manifest)
	if err != nil {
		return Manifest{}, nil, err
	}
	if len(records) != manifest.Records {
		return Manifest{}, nil, fmt.Errorf("kvrecords: %s gives %d records, and %s holds %d", ManifestFile, manifest.Records, RecordsFile, len(records))
	}
	return manifest, records, nil
}

func checkSums(files map[string][]byte) error {
	lines := strings.Split(strings.TrimSuffix(string(files[SumsFile]), "\n"), "\n")
	want := []string{ManifestFile, RecordsFile}
	if len(lines) != len(want) {
		return fmt.Errorf("kvrecords: %s holds %d lines, not one for each of %s", SumsFile, len(lines), strings.Join(want, " and "))
	}
	for index, line := range lines {
		sum, name, ok := strings.Cut(line, "  ")
		if !ok || name != want[index] {
			return fmt.Errorf("kvrecords: %s line %d is not the sum of %s", SumsFile, index+1, want[index])
		}
		got := sha256.Sum256(files[name])
		if hex.EncodeToString(got[:]) != sum {
			return fmt.Errorf("kvrecords: %s names a sum for %s that is not its sum", SumsFile, name)
		}
	}
	return nil
}

func readRecords(data []byte, manifest Manifest) ([]Record, error) {
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return nil, fmt.Errorf("kvrecords: %s's last line ends in no line feed", RecordsFile)
	}
	prefix := "$KV." + manifest.Bucket + "."
	var records []Record
	var last uint64
	reader := bufio.NewReader(bytes.NewReader(data))
	for number := 1; ; number++ {
		raw, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return records, nil
		}
		if err != nil {
			return nil, err
		}
		record, err := decodeLine(raw)
		if err != nil {
			return nil, fmt.Errorf("kvrecords: %s line %d: %w", RecordsFile, number, err)
		}
		if record.Seq <= last || record.Seq < manifest.FirstSeq || record.Seq > manifest.LastSeq {
			return nil, fmt.Errorf("kvrecords: %s line %d holds sequence %d, after %d, outside %d..%d or not increasing",
				RecordsFile, number, record.Seq, last, manifest.FirstSeq, manifest.LastSeq)
		}
		last = record.Seq
		if record.Key == "" {
			return nil, fmt.Errorf("kvrecords: %s line %d holds an empty key, which no stored message has", RecordsFile, number)
		}
		key, ok := strings.CutPrefix(record.Subject, prefix)
		if !ok || key != record.Key {
			return nil, fmt.Errorf("kvrecords: %s line %d's subject %q is not the key %q of %s", RecordsFile, number, record.Subject, record.Key, manifest.Bucket)
		}
		records = append(records, record)
	}
}
