package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const identifierWarningMessage = "dispatch: a write's identifier holds a lone carriage return (a CR that no line feed follows); a later release refuses it, so remove the lone CR"

const identifierAccessLogMessage = "dispatch: request"

type dispatchHealthzSnapshot struct {
	OK                bool   `json:"ok"`
	DB                bool   `json:"db"`
	Commit            string `json:"commit"`
	FleetCommit       string `json:"fleet_commit"`
	SchemaVersion     int64  `json:"schema_version"`
	OutboxPublisher   bool   `json:"outbox_publisher"`
	IdempotencyKeys   bool   `json:"idempotency_keys"`
	DecisionsStepOwed int64  `json:"decisions_step_owed"`
}

func parseDispatchHealthz(body []byte) (dispatchHealthzSnapshot, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return dispatchHealthzSnapshot{}, fmt.Errorf("decode /healthz JSON: %w", err)
	}
	for _, req := range []string{"ok", "db", "commit", "schema_version", "idempotency_keys"} {
		if _, ok := raw[req]; !ok {
			return dispatchHealthzSnapshot{}, fmt.Errorf("/healthz missing required member %q", req)
		}
	}
	var snap dispatchHealthzSnapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		return dispatchHealthzSnapshot{}, fmt.Errorf("decode /healthz fields: %w", err)
	}
	return snap, nil
}

type parsedRefusalBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

type parsedRefusalAnswer struct {
	Status        int
	Header        http.Header
	Code          string
	Error         string
	ContentLength int
	RawBody       []byte
}

func parseRawHTTPHeaders(headersRaw []byte) (int, http.Header, error) {
	reader := bufio.NewReader(bytes.NewReader(headersRaw))
	statusLine, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return 0, nil, fmt.Errorf("read HTTP status line: %w", err)
	}
	statusLine = strings.TrimRight(statusLine, "\r\n")
	parts := strings.SplitN(statusLine, " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/") {
		return 0, nil, fmt.Errorf("malformed HTTP status line %q", statusLine)
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, nil, fmt.Errorf("parse HTTP status %q: %w", parts[1], err)
	}
	tp := textproto.NewReader(reader)
	mimeHeader, err := tp.ReadMIMEHeader()
	if err != nil && err != io.EOF {
		return 0, nil, fmt.Errorf("parse HTTP headers: %w", err)
	}
	return status, http.Header(mimeHeader), nil
}

func parseRefusalBody(body []byte) (parsedRefusalBody, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return parsedRefusalBody{}, fmt.Errorf("decode refusal JSON: %w", err)
	}
	var out parsedRefusalBody
	if err := json.Unmarshal(body, &out); err != nil {
		return parsedRefusalBody{}, fmt.Errorf("decode refusal members: %w", err)
	}
	if out.Code == "" || out.Error == "" {
		return parsedRefusalBody{}, fmt.Errorf("refusal body requires non-empty code and error (got code=%q error=%q)", out.Code, out.Error)
	}
	return out, nil
}

func parseRefusalAnswer(headersRaw, body []byte) (parsedRefusalAnswer, error) {
	status, header, err := parseRawHTTPHeaders(headersRaw)
	if err != nil {
		return parsedRefusalAnswer{}, err
	}
	rb, err := parseRefusalBody(body)
	if err != nil {
		return parsedRefusalAnswer{}, err
	}
	cl := -1
	if rawCL := header.Get("Content-Length"); rawCL != "" {
		n, err := strconv.Atoi(strings.TrimSpace(rawCL))
		if err != nil {
			return parsedRefusalAnswer{}, fmt.Errorf("parse Content-Length %q: %w", rawCL, err)
		}
		cl = n
	}
	return parsedRefusalAnswer{
		Status:        status,
		Header:        header,
		Code:          rb.Code,
		Error:         rb.Error,
		ContentLength: cl,
		RawBody:       bytes.Clone(body),
	}, nil
}

type parsedIdentifierWarning struct {
	Time  string
	Level string
	Route string
	Field string
	Raw   string
}

type parsedAccessLine struct {
	Time       string
	Method     string
	Route      string
	Path       string
	CallerKind string
	Caller     string
	Host       string
	UserAgent  string
	Status     int
	Bytes      int
	Raw        string
}

type parsedDispatchLogs struct {
	AllLines []string
	Warnings []parsedIdentifierWarning
	Access   []parsedAccessLine
}

// parseSlogTextLine parses one slog.TextHandler line into unquoted key=value fields.
func parseSlogTextLine(line string) map[string]string {
	fields := map[string]string{}
	for rest := strings.TrimSpace(line); rest != ""; rest = strings.TrimLeft(rest, " ") {
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 {
			break
		}
		key := rest[:eq]
		rest = rest[eq+1:]
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				break
			}
			unq, err := strconv.Unquote(quoted)
			if err != nil {
				break
			}
			fields[key] = unq
			rest = rest[len(quoted):]
			continue
		}
		end := strings.IndexByte(rest, ' ')
		if end < 0 {
			end = len(rest)
		}
		fields[key] = rest[:end]
		rest = rest[end:]
	}
	return fields
}

var (
	identifierRouteMethodRE  = regexp.MustCompile(`^[A-Z]{1,16}$`)
	identifierRoutePatternRE = regexp.MustCompile(`^(/[A-Za-z0-9._~{}$/-]*|unmatched|refused)$`)
)

// identifierRoutesHit is each distinct method and route pair the access lines of raw, a Dispatch
// process's output, name, as "<method> <route>", sorted: the route is the pattern the server
// mounted, or the word a line names a request no route took by (unmatched, refused), so no text a
// caller wrote reaches a pair. An access line whose method or route is not of that form gives
// "? ?", which a reader takes for a request it cannot place.
func identifierRoutesHit(raw string) []string {
	var pairs []string
	for _, line := range strings.Split(raw, "\n") {
		fields := parseSlogTextLine(line)
		if fields["msg"] != identifierAccessLogMessage {
			continue
		}
		pair := "? ?"
		if method, route := fields["method"], fields["route"]; identifierRouteMethodRE.MatchString(method) && identifierRoutePatternRE.MatchString(route) {
			pair = method + " " + route
		}
		pairs = append(pairs, pair)
	}
	slices.Sort(pairs)
	return slices.Compact(pairs)
}

func parseDispatchLogOutput(raw []byte) (parsedDispatchLogs, error) {
	var out parsedDispatchLogs
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		out.AllLines = append(out.AllLines, line)
		fields := parseSlogTextLine(line)
		switch fields["msg"] {
		case identifierWarningMessage:
			if fields["route"] == "" || fields["field"] == "" {
				return out, fmt.Errorf("identifier warning line missing route or field: %s", line)
			}
			out.Warnings = append(out.Warnings, parsedIdentifierWarning{
				Time:  fields["time"],
				Level: fields["level"],
				Route: fields["route"],
				Field: fields["field"],
				Raw:   line,
			})
		case identifierAccessLogMessage:
			status, err := strconv.Atoi(fields["status"])
			if err != nil {
				return out, fmt.Errorf("access line invalid status %q: %w", fields["status"], err)
			}
			nBytes, err := strconv.Atoi(fields["bytes"])
			if err != nil {
				return out, fmt.Errorf("access line invalid bytes %q: %w", fields["bytes"], err)
			}
			out.Access = append(out.Access, parsedAccessLine{
				Time:       fields["time"],
				Method:     fields["method"],
				Route:      fields["route"],
				Path:       fields["path"],
				CallerKind: fields["caller_kind"],
				Caller:     fields["caller"],
				Host:       fields["host"],
				UserAgent:  fields["user_agent"],
				Status:     status,
				Bytes:      nBytes,
				Raw:        line,
			})
		}
	}
	if err := scanner.Err(); err != nil {
		return out, fmt.Errorf("scan dispatch logs: %w", err)
	}
	return out, nil
}

type parsedCLIOutcome struct {
	Kind      string
	ExitCode  int
	Code      string
	Message   string
	Method    string
	URL       string
	Attempts  int
	Unsettled bool
}

var cliRefusalPattern = regexp.MustCompile(`^([A-Z][A-Z0-9_]+): (.+)$`)
var cliUnsettledPattern = regexp.MustCompile(`^(POST|PUT|PATCH|DELETE) (\S+) failed on its last attempt \(.*\) \(the last of (\d+) attempts\), and an attempt of the write may have reached Dispatch, so it may or may not have taken effect\.`)

func parseDispatchCLIOutcome(stdout, stderr []byte, exitCode int) (parsedCLIOutcome, error) {
	combined := strings.TrimSpace(string(stdout))
	if combined == "" {
		combined = strings.TrimSpace(string(stderr))
	}
	if exitCode == 0 {
		return parsedCLIOutcome{Kind: "ok", ExitCode: 0, Message: combined}, nil
	}
	if combined == "" {
		return parsedCLIOutcome{}, fmt.Errorf("non-zero CLI exit %d produced empty stdout and stderr", exitCode)
	}
	if m := cliUnsettledPattern.FindStringSubmatch(combined); m != nil {
		attempts, err := strconv.Atoi(m[3])
		if err != nil {
			return parsedCLIOutcome{}, fmt.Errorf("parse CLI unsettled attempts %q: %w", m[3], err)
		}
		return parsedCLIOutcome{
			Kind:      "unsettled",
			ExitCode:  exitCode,
			Method:    m[1],
			URL:       m[2],
			Attempts:  attempts,
			Unsettled: true,
			Message:   combined,
		}, nil
	}
	firstLine, _, _ := strings.Cut(combined, "\n")
	if m := cliRefusalPattern.FindStringSubmatch(firstLine); m != nil {
		return parsedCLIOutcome{
			Kind:     "refusal",
			ExitCode: exitCode,
			Code:     m[1],
			Message:  m[2],
		}, nil
	}
	return parsedCLIOutcome{}, fmt.Errorf("unrecognized CLI error outcome (exit %d): %q", exitCode, firstLine)
}

func countCRStats(s string) (crCount, crlfCount int, hasLoneCR bool) {
	for i := range len(s) {
		if s[i] == '\r' {
			crCount++
			if i+1 < len(s) && s[i+1] == '\n' {
				crlfCount++
			} else {
				hasLoneCR = true
			}
		}
	}
	return crCount, crlfCount, hasLoneCR
}

type parsedJSONRequest struct {
	Fields      map[string]any
	Name        string
	HasName     bool
	NameCRCount int
	NameCRLF    int
	NameHasLone bool
	NameSHA256  string
}

func parseJSONRequestBody(body []byte) (parsedJSONRequest, error) {
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		return parsedJSONRequest{}, fmt.Errorf("decode JSON request: %w", err)
	}
	res := parsedJSONRequest{Fields: fields}
	if rawName, ok := fields["name"]; ok {
		name, ok := rawName.(string)
		if !ok {
			return parsedJSONRequest{}, fmt.Errorf("JSON request name is %T, want string", rawName)
		}
		res.HasName = true
		res.Name = name
		res.NameCRCount, res.NameCRLF, res.NameHasLone = countCRStats(name)
		res.NameSHA256 = sha256HexString(name)
	}
	return res, nil
}

type parsedMultipartPart struct {
	FormName       string
	Filename       string
	RawDisposition string
	ContentType    string
	Body           []byte
	BodySHA256     string
	CRCount        int
	CRLFCount      int
	HasLoneCR      bool
}

type parsedMultipartRequest struct {
	Boundary string
	Parts    []parsedMultipartPart
}

func (m parsedMultipartRequest) fieldPart(name string) (parsedMultipartPart, bool) {
	for _, p := range m.Parts {
		if p.FormName == name {
			return p, true
		}
	}
	return parsedMultipartPart{}, false
}

func parseMultipartRequest(contentType string, body []byte) (parsedMultipartRequest, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return parsedMultipartRequest{}, fmt.Errorf("parse multipart Content-Type %q: %w", contentType, err)
	}
	if mediaType != "multipart/form-data" || params["boundary"] == "" {
		return parsedMultipartRequest{}, fmt.Errorf("Content-Type %q is not multipart/form-data with boundary", contentType)
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	out := parsedMultipartRequest{Boundary: params["boundary"]}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return parsedMultipartRequest{}, fmt.Errorf("read multipart part: %w", err)
		}
		data, err := io.ReadAll(part)
		_ = part.Close()
		if err != nil {
			return parsedMultipartRequest{}, fmt.Errorf("read multipart part body: %w", err)
		}
		cr, crlf, lone := countCRStats(string(data))
		sum := sha256.Sum256(data)
		out.Parts = append(out.Parts, parsedMultipartPart{
			FormName:       part.FormName(),
			Filename:       part.FileName(),
			RawDisposition: part.Header.Get("Content-Disposition"),
			ContentType:    part.Header.Get("Content-Type"),
			Body:           data,
			BodySHA256:     hex.EncodeToString(sum[:]),
			CRCount:        cr,
			CRLFCount:      crlf,
			HasLoneCR:      lone,
		})
	}
	if len(out.Parts) == 0 {
		return parsedMultipartRequest{}, fmt.Errorf("multipart body contained no parts")
	}
	return out, nil
}

type nativeListenerHealthz struct {
	Status            string `json:"status"`
	ConsumerNames     string `json:"consumer_names"`
	OIDC              bool   `json:"oidc"`
	SessionCacheReady bool   `json:"session_cache_ready"`
	SessionCacheSize  int    `json:"session_cache_size"`
	HasCommitField    bool   `json:"-"`
}

func parseNativeListenerHealthz(body []byte) (nativeListenerHealthz, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nativeListenerHealthz{}, fmt.Errorf("decode listener /healthz: %w", err)
	}
	var out nativeListenerHealthz
	if err := json.Unmarshal(body, &out); err != nil {
		return nativeListenerHealthz{}, fmt.Errorf("decode listener /healthz fields: %w", err)
	}
	if out.Status == "" {
		return nativeListenerHealthz{}, fmt.Errorf("listener /healthz missing status")
	}
	_, out.HasCommitField = raw["commit"]
	return out, nil
}

type nativeListenerRegistration struct {
	Status    int
	SessionID string   `json:"session_id"`
	MachineID string   `json:"machine_id"`
	Dir       string   `json:"dir"`
	Topics    []string `json:"topics"`
	Warnings  []string `json:"warnings"`
	Error     string   `json:"error"`
	Expected  []string `json:"expected"`
}

func parseNativeListenerRegistration(status int, body []byte) (nativeListenerRegistration, error) {
	var out nativeListenerRegistration
	if err := json.Unmarshal(body, &out); err != nil {
		return nativeListenerRegistration{}, fmt.Errorf("decode listener registration (%d): %w", status, err)
	}
	out.Status = status
	if status >= 200 && status < 300 {
		if out.SessionID == "" || out.MachineID == "" {
			return nativeListenerRegistration{}, fmt.Errorf("listener %d registration missing session_id or machine_id", status)
		}
	} else if out.Error == "" {
		return nativeListenerRegistration{}, fmt.Errorf("listener %d refusal missing error field", status)
	}
	return out, nil
}

type nativeListenerInterest struct {
	SessionID string   `json:"session_id"`
	MachineID string   `json:"machine_id"`
	Dir       string   `json:"dir"`
	Topics    []string `json:"topics"`
	UpdatedAt int64    `json:"updated_at"`
	LastSeen  int64    `json:"last_seen"`
}

func parseNativeListenerInterests(body []byte) ([]nativeListenerInterest, error) {
	var items []nativeListenerInterest
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("decode listener /v1/interests: %w", err)
	}
	return items, nil
}

type nativeListenerTmuxPlace struct {
	Socket      string `json:"socket"`
	ServerPID   string `json:"server_pid"`
	SessionName string `json:"session_name"`
	WindowID    string `json:"window_id"`
	WindowName  string `json:"window_name"`
	PaneID      string `json:"pane_id"`
	Layout      string `json:"layout"`
}

type nativeListenerSession struct {
	SessionID    string                   `json:"session_id"`
	State        string                   `json:"state"`
	MachineID    string                   `json:"machine_id"`
	Host         string                   `json:"host"`
	Dir          string                   `json:"dir"`
	Title        string                   `json:"title"`
	Capabilities []string                 `json:"capabilities"`
	Topics       []string                 `json:"topics"`
	Roles        []string                 `json:"roles"`
	Delivery     string                   `json:"delivery"`
	TmuxPlace    *nativeListenerTmuxPlace `json:"tmux_place,omitempty"`
}

func parseNativeListenerSessions(body []byte) ([]nativeListenerSession, error) {
	var items []nativeListenerSession
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("decode listener /v1/sessions: %w", err)
	}
	return items, nil
}

type nativeListenerError struct {
	Status        int
	Code          string `json:"code"`
	Error         string `json:"error"`
	Reason        string `json:"reason"`
	Holder        string `json:"holder"`
	HolderState   string `json:"holder_state"`
	ClaimRevision int64  `json:"claim_revision"`
	ClaimReleased bool   `json:"claim_released"`
}

func parseNativeListenerError(status int, body []byte) (nativeListenerError, error) {
	var out nativeListenerError
	if err := json.Unmarshal(body, &out); err != nil {
		return nativeListenerError{}, fmt.Errorf("decode listener error (%d): %w", status, err)
	}
	out.Status = status
	if out.Error == "" {
		return nativeListenerError{}, fmt.Errorf("listener error (%d) missing error message", status)
	}
	return out, nil
}

type parsedRawHTTPResponse struct {
	Status     int
	RawHeaders map[string][]string
	Body       []byte
}

// parseRawHTTPResponse parses a raw TCP HTTP/1.1 response without rejecting
// interior CR bytes inside header values, which Go's net/http parser rejects.
func parseRawHTTPResponse(raw []byte) (parsedRawHTTPResponse, error) {
	sep := bytes.Index(raw, []byte("\r\n\r\n"))
	sepLen := 4
	if sep < 0 {
		sep = bytes.Index(raw, []byte("\n\n"))
		sepLen = 2
	}
	if sep < 0 {
		return parsedRawHTTPResponse{}, fmt.Errorf("raw HTTP response lacks header/body separator")
	}
	headBytes := raw[:sep]
	body := bytes.Clone(raw[sep+sepLen:])

	lines := bytes.Split(headBytes, []byte("\r\n"))
	if len(lines) == 1 {
		lines = bytes.Split(headBytes, []byte("\n"))
	}
	if len(lines) == 0 {
		return parsedRawHTTPResponse{}, fmt.Errorf("raw HTTP response empty")
	}
	statusParts := strings.SplitN(string(lines[0]), " ", 3)
	if len(statusParts) < 2 || !strings.HasPrefix(statusParts[0], "HTTP/") {
		return parsedRawHTTPResponse{}, fmt.Errorf("malformed raw HTTP status line %q", string(lines[0]))
	}
	status, err := strconv.Atoi(statusParts[1])
	if err != nil {
		return parsedRawHTTPResponse{}, fmt.Errorf("invalid raw HTTP status %q: %w", statusParts[1], err)
	}
	headers := map[string][]string{}
	for _, line := range lines[1:] {
		idx := bytes.IndexByte(line, ':')
		if idx <= 0 {
			return parsedRawHTTPResponse{}, fmt.Errorf("malformed raw HTTP header line %q", string(line))
		}
		key := http.CanonicalHeaderKey(strings.TrimSpace(string(line[:idx])))
		val := strings.TrimLeft(string(line[idx+1:]), " \t")
		headers[key] = append(headers[key], val)
	}
	return parsedRawHTTPResponse{
		Status:     status,
		RawHeaders: headers,
		Body:       body,
	}, nil
}

type parsedRouteRoster struct {
	Answered   bool   `json:"answered"`
	Reason     string `json:"reason"`
	RetryAfter string `json:"retry_after"`
	Sessions   []any  `json:"sessions"`
}

func parseRouteRosterResponse(body []byte) (parsedRouteRoster, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return parsedRouteRoster{}, fmt.Errorf("decode route-roster JSON: %w", err)
	}
	if _, ok := raw["answered"]; !ok {
		return parsedRouteRoster{}, fmt.Errorf("route-roster JSON missing answered field")
	}
	var out parsedRouteRoster
	if err := json.Unmarshal(body, &out); err != nil {
		return parsedRouteRoster{}, fmt.Errorf("decode route-roster fields: %w", err)
	}
	return out, nil
}

// identifierInventoryControl is an entry's control forms: the forms its field is sent in with a
// lone CR, and the answer W's warning build gives them. Base names, by form, B's own answer to a
// control form B's main refuses where W accepts it; B answers every other control form as W does.
type identifierInventoryControl struct {
	Form          string                               `json:"form"`
	Forms         []string                             `json:"forms"`
	WarningStatus int                                  `json:"warningStatus"`
	WarningCode   string                               `json:"warningCode"`
	Dependency    string                               `json:"dependency"`
	NeedsCapture  bool                                 `json:"needsCapture"`
	Base          map[string]identifierInventoryAnswer `json:"base"`
}

// identifierInventoryAnswer is one build's answer to a form: its status and, for a refusal, its
// code.
type identifierInventoryAnswer struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
}

type identifierInventoryCompat struct {
	Form            string   `json:"form"`
	Status          int      `json:"status"`
	Code            string   `json:"code"`
	Effects         []string `json:"effects"`
	KeyStoresAnswer bool     `json:"keyStoresAnswer"`
}

type identifierInventoryOrdinary struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
}

type identifierInventoryEntry struct {
	ID           string                      `json:"id"`
	Row          int                         `json:"row"`
	Method       string                      `json:"method"`
	Pattern      string                      `json:"pattern"`
	Version      int                         `json:"version"`
	Field        string                      `json:"field"`
	Branch       string                      `json:"branch"`
	Class        string                      `json:"class"`
	Code         string                      `json:"code"`
	Status       int                         `json:"status"`
	Keyed        bool                        `json:"keyed"`
	TestHook     bool                        `json:"testHook"`
	Effects      []string                    `json:"effects"`
	Control      *identifierInventoryControl `json:"control"`
	NoControl    string                      `json:"noControl"`
	Unreachable  bool                        `json:"unreachable"`
	AnsweredBy   map[string]string           `json:"answeredBy"`
	Compat       []identifierInventoryCompat `json:"compat"`
	Ordinary     identifierInventoryOrdinary `json:"ordinary"`
	WarningBuild string                      `json:"warningBuild"`
	WarningSince string                      `json:"warningSince"`
	Boundary     string                      `json:"boundary"`
	Via          []string                    `json:"via"`
	Notes        string                      `json:"notes"`
}

func (e identifierInventoryEntry) warningBuildMode() string {
	if e.WarningBuild == "" {
		return "reads"
	}
	return e.WarningBuild
}

type identifierInventoryFile struct {
	Version int                        `json:"version"`
	Entries []identifierInventoryEntry `json:"entries"`
}

// The classes of an inventory entry, which the inventory's provenanceLegend defines.
const (
	entryClassRefuses      = "refuses"
	entryClassCompat       = "compat"
	entryClassReads        = "reads"
	entryClassUnreadAtBase = "unread-at-base"
)

// knownIdentifierEntryClasses is every class the harness reads; an entry of any other class, the
// empty one included, registers no form.
var knownIdentifierEntryClasses = []string{entryClassRefuses, entryClassCompat, entryClassReads, entryClassUnreadAtBase}

// identifierLoneCRForms are the forms that send the entry's field with a lone CR in it.
var identifierLoneCRForms = []string{"leading", "interior", "trailing", "only"}

type identifierFormClass string

const (
	formClassControl    identifierFormClass = "control"
	formClassCompat     identifierFormClass = "compat"
	formClassAnsweredBy identifierFormClass = "answered-by"
	// formClassOrdinary is the ordinary form's class, and the class of each lone-CR form of an
	// unread-at-base entry, whose field no build reads: each build answers such a form as it
	// answers the ordinary form.
	formClassOrdinary    identifierFormClass = "ordinary"
	formClassLineEndings identifierFormClass = "line-endings"
)

// identifierFormSpec is what each build answers one form of an entry. Base is B's answer to a
// control form where the entry's control.base gives one, nil where B answers the form as W.
type identifierFormSpec struct {
	Form           string
	CanonicalForm  string
	Class          identifierFormClass
	WarningStatus  int
	WarningCode    string
	HeadStatus     int
	HeadCode       string
	RefusalField   string
	Compat         *identifierInventoryCompat
	AnsweredTarget string
	Base           *identifierInventoryAnswer
}

var knownIdentifierForms = []string{
	"leading",
	"interior",
	"trailing",
	"only",
	"after-ref",
	"after-ref-tail",
	"ordinary",
	"lf",
	"crlf",
	"lone-cr",
}

func isKnownIdentifierForm(form string) bool {
	return slices.Contains(knownIdentifierForms, form)
}

// identifierInventoryBaseProblem refuses an entry's control.base that would say B's answer other
// than where B's main refuses a control form W accepts: a base on an entry of another class than
// refuses, whose lone-CR forms are not control forms, a base for a form outside the entry's
// control forms, or for its control.form, which the families that send one form for the entry
// send to B expecting W's answer, and a base answer that is no refusal or is W's own answer.
func identifierInventoryBaseProblem(entry identifierInventoryEntry) error {
	if entry.Control == nil || len(entry.Control.Base) == 0 {
		return nil
	}
	forms := entry.Control.Forms
	if len(forms) == 0 {
		forms = []string{entry.Control.Form}
	}
	for _, form := range slices.Sorted(maps.Keys(entry.Control.Base)) {
		base := entry.Control.Base[form]
		switch {
		case entry.Class != entryClassRefuses:
			return fmt.Errorf("entry %s: control.base[%q] on an entry of class %q, which has no control forms", entry.ID, form, entry.Class)
		case !slices.Contains(forms, form):
			return fmt.Errorf("entry %s: control.base names form %q, which is none of its control forms %q", entry.ID, form, forms)
		case form == entry.Control.Form:
			return fmt.Errorf("entry %s: control.base names its control.form %q, which B must answer as W's warning build does", entry.ID, form)
		case base.Status < http.StatusBadRequest || base.Code == "" || base.Status == entry.Control.WarningStatus:
			return fmt.Errorf("entry %s: control.base[%q] is %d %q, which is no refusal of a form W's warning build answers %d", entry.ID, form, base.Status, base.Code, entry.Control.WarningStatus)
		}
	}
	return nil
}

// identifierBaseAnswerProblem names how B's answer, status and body, to a form differs from the
// answer spec gives B, "" where it does not: spec's Base where the entry gives one, and otherwise
// W's warning-build answer, its code only where W refuses. head is whether B's request was a HEAD,
// whose refusal carries no body.
func identifierBaseAnswerProblem(spec identifierFormSpec, head bool, status int, body []byte) string {
	want, code, source := spec.WarningStatus, spec.WarningCode, "warning baseline"
	if spec.Base != nil {
		want, code, source = spec.Base.Status, spec.Base.Code, "control.base"
	}
	switch {
	case status != want:
		return fmt.Sprintf("status=%d, want %s %d", status, source, want)
	case code == "":
		return ""
	case head:
		if len(body) != 0 {
			return fmt.Sprintf("HEAD refusal carried %d body bytes, want 0", len(body))
		}
		return ""
	}
	rb, err := parseRefusalBody(body)
	if err != nil {
		return fmt.Sprintf("%s refusal body invalid: %v", source, err)
	}
	if rb.Code != code {
		return fmt.Sprintf("code=%q, want %s %q", rb.Code, source, code)
	}
	return ""
}

func classifyIdentifierForm(entry identifierInventoryEntry, byID map[string]identifierInventoryEntry, form string) (identifierFormSpec, error) {
	if entry.Unreachable {
		return identifierFormSpec{}, fmt.Errorf("entry %s is marked unreachable (%s) and must not register request forms", entry.ID, entry.NoControl)
	}
	if !slices.Contains(knownIdentifierEntryClasses, entry.Class) {
		return identifierFormSpec{}, fmt.Errorf("entry %s: class %q is none of %q, so the harness cannot tell what any build answers its forms", entry.ID, entry.Class, knownIdentifierEntryClasses)
	}
	if err := identifierInventoryBaseProblem(entry); err != nil {
		return identifierFormSpec{}, err
	}
	canonical := form
	if form == "lone-cr" {
		if entry.Control == nil || entry.Control.Form == "" {
			return identifierFormSpec{}, fmt.Errorf("entry %s has no control.form for legacy alias %q", entry.ID, form)
		}
		canonical = entry.Control.Form
	}

	if entry.Class == entryClassUnreadAtBase && slices.Contains(identifierLoneCRForms, canonical) {
		return identifierFormSpec{
			Form:          form,
			CanonicalForm: canonical,
			Class:         formClassOrdinary,
			WarningStatus: entry.Ordinary.Status,
			HeadStatus:    entry.Ordinary.Status,
		}, nil
	}

	if entry.Control != nil && (slices.Contains(entry.Control.Forms, canonical) || (len(entry.Control.Forms) == 0 && entry.Control.Form == canonical)) {
		spec := identifierFormSpec{
			Form:          form,
			CanonicalForm: canonical,
			Class:         formClassControl,
			WarningStatus: entry.Control.WarningStatus,
			WarningCode:   entry.Control.WarningCode,
			HeadStatus:    entry.Status,
			HeadCode:      entry.Code,
			RefusalField:  entry.Field,
		}
		if base, ok := entry.Control.Base[canonical]; ok {
			spec.Base = &base
		}
		return spec, nil
	}

	for i := range entry.Compat {
		if entry.Compat[i].Form == canonical {
			c := entry.Compat[i]
			return identifierFormSpec{
				Form:          form,
				CanonicalForm: canonical,
				Class:         formClassCompat,
				WarningStatus: c.Status,
				HeadStatus:    c.Status,
				HeadCode:      c.Code,
				RefusalField:  entry.Field,
				Compat:        &c,
			}, nil
		}
	}

	if targetID, ok := entry.AnsweredBy[canonical]; ok {
		target, exists := byID[targetID]
		if !exists {
			return identifierFormSpec{}, fmt.Errorf("entry %s answeredBy[%q] references unknown entry %q", entry.ID, canonical, targetID)
		}
		if target.Control == nil {
			return identifierFormSpec{}, fmt.Errorf("entry %s answeredBy[%q] target %q has nil control", entry.ID, canonical, targetID)
		}
		return identifierFormSpec{
			Form:           form,
			CanonicalForm:  canonical,
			Class:          formClassAnsweredBy,
			WarningStatus:  target.Control.WarningStatus,
			WarningCode:    target.Control.WarningCode,
			HeadStatus:     target.Status,
			HeadCode:       target.Code,
			RefusalField:   target.Field,
			AnsweredTarget: targetID,
		}, nil
	}

	if canonical == "ordinary" {
		return identifierFormSpec{
			Form:          form,
			CanonicalForm: canonical,
			Class:         formClassOrdinary,
			WarningStatus: entry.Ordinary.Status,
			HeadStatus:    entry.Ordinary.Status,
		}, nil
	}
	if canonical == "lf" || canonical == "crlf" {
		return identifierFormSpec{
			Form:          form,
			CanonicalForm: canonical,
			Class:         formClassLineEndings,
		}, nil
	}

	return identifierFormSpec{}, fmt.Errorf("entry %s: form %q is not in control.forms, compat, answeredBy, ordinary, lf or crlf; allowed=%v",
		entry.ID, form, requiredFormsForEntry(entry))
}

func requiredFormsForEntry(entry identifierInventoryEntry) []string {
	if entry.Unreachable {
		return nil
	}
	var forms []string
	add := func(f string) {
		if f != "" && !slices.Contains(forms, f) {
			forms = append(forms, f)
		}
	}
	if entry.Control != nil {
		if len(entry.Control.Forms) > 0 {
			for _, f := range entry.Control.Forms {
				add(f)
			}
		} else {
			add(entry.Control.Form)
		}
	}
	for _, c := range entry.Compat {
		add(c.Form)
	}
	if entry.Class == entryClassUnreadAtBase {
		for _, f := range identifierLoneCRForms {
			add(f)
		}
	}
	if len(entry.AnsweredBy) > 0 {
		keys := make([]string, 0, len(entry.AnsweredBy))
		for k := range entry.AnsweredBy {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			add(k)
		}
	}
	add("ordinary")
	add("lf")
	add("crlf")
	return forms
}

// registerIdentifierByName keeps family registration init-order-independent: an unimplemented
// skeleton registered after a real implementation (from a file sorting before
// identifier_refusals_e2e_test.go) never overwrites it, and two real implementations under one
// name fail fast rather than silently depending on file sort order.
func registerIdentifierByName[T any](m map[string]T, order []string, name string, item T, implemented func(T) bool) []string {
	if name == "" {
		panic("registerIdentifierFamily requires non-empty name")
	}
	existing, exists := m[name]
	if !exists {
		m[name] = item
		return append(order, name)
	}
	if implemented(existing) {
		if !implemented(item) {
			return order
		}
		panic("duplicate implemented identifier family: " + name)
	}
	m[name] = item
	return order
}

func TestIdentifierRefusalParsersReadCapturedOutput(t *testing.T) {
	t.Parallel()

	fixtureDir := filepath.Join("testdata", "identifier-refusals")
	readFixture := func(t *testing.T, name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(fixtureDir, name))
		if err != nil {
			t.Fatalf("read fixture %s: %v", name, err)
		}
		return data
	}

	t.Run("health-warning", func(t *testing.T) {
		raw := readFixture(t, "health-warning.json")
		snap, err := parseDispatchHealthz(raw)
		if err != nil {
			t.Fatalf("parse health-warning.json: %v", err)
		}
		if !snap.OK || !snap.DB || !snap.IdempotencyKeys {
			t.Fatalf("unexpected health flags: %+v", snap)
		}
		if snap.Commit != "6cece6d2631cdcae657df24b08c873a9acc6e08d" || snap.FleetCommit != snap.Commit {
			t.Fatalf("unexpected health commit: %+v", snap)
		}
		if snap.SchemaVersion != 20261211035406 {
			t.Fatalf("unexpected schema_version %d", snap.SchemaVersion)
		}
		if _, err := parseDispatchHealthz([]byte(`{"ok":true}`)); err == nil {
			t.Fatal("missing required /healthz members must fail")
		}
	})

	t.Run("refusal-v1-and-v2", func(t *testing.T) {
		for _, base := range []string{
			"refusal-v1-interior-lone-cr",
			"refusal-v1-leading-lone-cr",
			"refusal-v2-interior-lone-cr",
			"refusal-v2-leading-lone-cr",
		} {
			hdr := readFixture(t, base+".headers")
			body := readFixture(t, base+".body")
			ans, err := parseRefusalAnswer(hdr, body)
			if err != nil {
				t.Fatalf("parse %s: %v", base, err)
			}
			if ans.Status != http.StatusBadRequest || ans.Code != "RESULT_INPUT" {
				t.Fatalf("%s: got %d %s, want 400 RESULT_INPUT", base, ans.Status, ans.Code)
			}
			if ans.ContentLength != len(body) {
				t.Fatalf("%s: Content-Length=%d body=%d", base, ans.ContentLength, len(body))
			}
			if strings.HasPrefix(base, "refusal-v1-") && ans.Header.Get("Deprecation") == "" {
				t.Fatalf("%s: v1 refusal missing Deprecation header", base)
			}
			if ans.Header.Get("Link") == "" {
				t.Fatalf("%s: refusal missing Link header", base)
			}
		}
	})

	t.Run("accepted-uploads-and-results", func(t *testing.T) {
		for _, base := range []string{
			"accepted-upload-v1-lone-cr",
			"accepted-upload-v1-ordinary",
			"accepted-upload-v2-lone-cr",
			"accepted-upload-v2-ordinary",
			"accepted-result-v1-ordinary",
			"accepted-result-v1-after-ref-lone-cr",
			"accepted-result-v1-after-ref-tail-lone-cr",
			"accepted-result-v2-ordinary",
			"accepted-result-v2-after-ref-lone-cr",
			"accepted-result-v2-after-ref-tail-lone-cr",
		} {
			hdr := readFixture(t, base+".headers")
			body := readFixture(t, base+".body")
			status, header, err := parseRawHTTPHeaders(hdr)
			if err != nil {
				t.Fatalf("parse headers %s: %v", base, err)
			}
			if status != http.StatusCreated {
				t.Fatalf("%s: status=%d want 201", base, status)
			}
			if header.Get("Content-Type") != "application/json" {
				t.Fatalf("%s: Content-Type=%q want application/json", base, header.Get("Content-Type"))
			}
			val, err := decodeStrictJSON(body)
			if err != nil {
				t.Fatalf("decode JSON %s: %v", base, err)
			}
			obj, ok := val.(map[string]any)
			if !ok {
				t.Fatalf("%s: expected JSON object", base)
			}
			if strings.HasPrefix(base, "accepted-upload-") {
				if _, ok := obj["artifact"]; !ok {
					t.Fatalf("%s: upload response missing artifact", base)
				}
			} else if _, ok := obj["result"]; !ok {
				t.Fatalf("%s: result response missing result", base)
			}
		}
	})

	t.Run("warning-access-silence-stderr", func(t *testing.T) {
		warnLogs, err := parseDispatchLogOutput(readFixture(t, "warning.stderr"))
		if err != nil {
			t.Fatalf("parse warning.stderr: %v", err)
		}
		if len(warnLogs.Warnings) != 1 {
			t.Fatalf("warning.stderr: got %d warnings, want 1", len(warnLogs.Warnings))
		}
		if warnLogs.Warnings[0].Route != "POST /api/v1/issues" || warnLogs.Warnings[0].Field != "labels" {
			t.Fatalf("warning.stderr: unexpected warning %+v", warnLogs.Warnings[0])
		}
		if len(warnLogs.Access) != 1 || warnLogs.Access[0].Status != http.StatusCreated || warnLogs.Access[0].UserAgent != "l3242-capture-lone-cr-label-UA" {
			t.Fatalf("warning.stderr: unexpected access %+v", warnLogs.Access)
		}

		accLogs, err := parseDispatchLogOutput(readFixture(t, "access.stderr"))
		if err != nil {
			t.Fatalf("parse access.stderr: %v", err)
		}
		if len(accLogs.Warnings) != 1 || accLogs.Warnings[0].Field != "session_id" {
			t.Fatalf("access.stderr: unexpected warnings %+v", accLogs.Warnings)
		}
		if len(accLogs.Access) != 1 || accLogs.Access[0].Status != http.StatusNoContent || !strings.Contains(accLogs.Access[0].Path, "%0D") {
			t.Fatalf("access.stderr: unexpected access %+v", accLogs.Access)
		}

		silLogs, err := parseDispatchLogOutput(readFixture(t, "silence.stderr"))
		if err != nil {
			t.Fatalf("parse silence.stderr: %v", err)
		}
		if len(silLogs.Warnings) != 0 {
			t.Fatalf("silence.stderr: got %d warnings, want 0", len(silLogs.Warnings))
		}
		if len(silLogs.Access) != 3 {
			t.Fatalf("silence.stderr: got %d access lines, want 3", len(silLogs.Access))
		}
	})

	t.Run("cli-outcomes", func(t *testing.T) {
		refusal, err := parseDispatchCLIOutcome(readFixture(t, "cli-refusal.stdout"), readFixture(t, "cli-refusal.stderr"), 1)
		if err != nil {
			t.Fatalf("parse cli-refusal: %v", err)
		}
		if refusal.Kind != "refusal" || refusal.Code != "ARTIFACT_INPUT" || refusal.Unsettled {
			t.Fatalf("unexpected cli-refusal outcome: %+v", refusal)
		}

		unsettled, err := parseDispatchCLIOutcome(readFixture(t, "cli-unsettled.stdout"), readFixture(t, "cli-unsettled.stderr"), 1)
		if err != nil {
			t.Fatalf("parse cli-unsettled: %v", err)
		}
		if unsettled.Kind != "unsettled" || !unsettled.Unsettled || unsettled.Attempts != 5 || unsettled.Method != "POST" {
			t.Fatalf("unexpected cli-unsettled outcome: %+v", unsettled)
		}

		if _, err := parseDispatchCLIOutcome([]byte("unrecognized output"), nil, 1); err == nil {
			t.Fatal("unrecognized CLI error outcome must fail parser")
		}
	})

	t.Run("cli-and-chromium-request-bodies", func(t *testing.T) {
		var jsonMeta struct {
			Expected struct {
				NameHasLoneCR bool   `json:"name_has_lone_cr"`
				NameSHA256    string `json:"name_sha256"`
			} `json:"expected_parsed_shape"`
		}
		if err := json.Unmarshal(readFixture(t, "cli-json.metadata.json"), &jsonMeta); err != nil {
			t.Fatal(err)
		}
		parsedJSON, err := parseJSONRequestBody(readFixture(t, "cli-json.request"))
		if err != nil {
			t.Fatalf("parse cli-json.request: %v", err)
		}
		if !parsedJSON.HasName || parsedJSON.NameHasLone != jsonMeta.Expected.NameHasLoneCR || parsedJSON.NameSHA256 != jsonMeta.Expected.NameSHA256 {
			t.Fatalf("cli-json parsed mismatch: got hasLone=%v sha=%s, want hasLone=%v sha=%s",
				parsedJSON.NameHasLone, parsedJSON.NameSHA256, jsonMeta.Expected.NameHasLoneCR, jsonMeta.Expected.NameSHA256)
		}

		for _, tc := range []struct {
			metaFile string
			bodyFile string
		}{
			{"cli-multipart.metadata.json", "cli-multipart.request"},
			{"cli-picture.metadata.json", "cli-picture.request"},
			{"chromium-upload-name.metadata.json", "chromium-upload-name.multipart"},
		} {
			var meta struct {
				ContentType string `json:"content_type"`
				Expected    struct {
					NameSHA256    string `json:"name_sha256"`
					NameHasLoneCR bool   `json:"name_has_lone_cr"`
					NameCRCount   int    `json:"name_cr_count"`
					NameCRLFCount int    `json:"name_crlf_count"`
				} `json:"expected_parsed_shape"`
			}
			if err := json.Unmarshal(readFixture(t, tc.metaFile), &meta); err != nil {
				t.Fatalf("decode %s: %v", tc.metaFile, err)
			}
			parsedMP, err := parseMultipartRequest(meta.ContentType, readFixture(t, tc.bodyFile))
			if err != nil {
				t.Fatalf("parse %s: %v", tc.bodyFile, err)
			}
			if meta.Expected.NameSHA256 != "" {
				namePart, ok := parsedMP.fieldPart("name")
				if !ok {
					t.Fatalf("%s: missing name part", tc.bodyFile)
				}
				if namePart.BodySHA256 != meta.Expected.NameSHA256 || namePart.HasLoneCR != meta.Expected.NameHasLoneCR || namePart.CRCount != meta.Expected.NameCRCount || namePart.CRLFCount != meta.Expected.NameCRLFCount {
					t.Fatalf("%s: name part mismatch got=(sha=%s lone=%v cr=%d crlf=%d) want=(sha=%s lone=%v cr=%d crlf=%d)",
						tc.bodyFile, namePart.BodySHA256, namePart.HasLoneCR, namePart.CRCount, namePart.CRLFCount,
						meta.Expected.NameSHA256, meta.Expected.NameHasLoneCR, meta.Expected.NameCRCount, meta.Expected.NameCRLFCount)
				}
			}
		}
	})

	t.Run("native-listener-and-retry-after-fixtures", func(t *testing.T) {
		var manifest struct {
			Fixtures []struct {
				File      string `json:"file"`
				RawSHA256 string `json:"raw_sha256"`
				RawBytes  *int   `json:"raw_bytes"`
			} `json:"fixtures"`
		}
		if err := json.Unmarshal(readFixture(t, "native-fixtures-manifest.json"), &manifest); err != nil {
			t.Fatalf("decode native-fixtures-manifest.json: %v", err)
		}
		if len(manifest.Fixtures) == 0 {
			t.Fatal("native-fixtures-manifest.json has no fixtures")
		}
		for _, entry := range manifest.Fixtures {
			if entry.File == "" || entry.RawSHA256 == "" || entry.RawBytes == nil {
				t.Fatalf("native-fixtures-manifest.json has an entry %q that names no file or pins no raw_sha256 and raw_bytes", entry.File)
			}
			data := readFixture(t, entry.File)
			sum := sha256.Sum256(data)
			if got := hex.EncodeToString(sum[:]); got != entry.RawSHA256 || len(data) != *entry.RawBytes {
				t.Fatalf("%s holds %d bytes with sha256 %s; native-fixtures-manifest.json pins %d bytes with sha256 %s",
					entry.File, len(data), got, *entry.RawBytes, entry.RawSHA256)
			}
		}

		for _, role := range []string{"w", "b"} {
			hz, err := parseNativeListenerHealthz(readFixture(t, "native-"+role+"-healthz.json"))
			if err != nil {
				t.Fatalf("parse native-%s-healthz.json: %v", role, err)
			}
			if hz.Status != "healthy" || !hz.OIDC || !hz.SessionCacheReady || hz.HasCommitField {
				t.Fatalf("native-%s-healthz unexpected: %+v", role, hz)
			}

			ordReg, err := parseNativeListenerRegistration(http.StatusOK, readFixture(t, "native-"+role+"-register-ordinary.json"))
			if err != nil || len(ordReg.Warnings) != 0 {
				t.Fatalf("native-%s-register-ordinary: err=%v reg=%+v", role, err, ordReg)
			}

			// Both W and B admit notifications.dispatch.>.<CR> with 0 warnings.
			dgtReg, err := parseNativeListenerRegistration(http.StatusOK, readFixture(t, "native-"+role+"-register-topic-dispatch-gt-cr.json"))
			if err != nil || len(dgtReg.Warnings) != 0 {
				t.Fatalf("native-%s-register-topic-dispatch-gt-cr: err=%v reg=%+v", role, err, dgtReg)
			}
			if !strings.Contains(strings.Join(dgtReg.Topics, ","), "\r") {
				t.Fatalf("native-%s-register-topic-dispatch-gt-cr expected CR topic admitted, got %v", role, dgtReg.Topics)
			}

			// Leading '>' topic is dropped with 1 warning.
			leadReg, err := parseNativeListenerRegistration(http.StatusOK, readFixture(t, "native-"+role+"-register-topic-leading-gt-cr.json"))
			if err != nil || len(leadReg.Warnings) != 1 {
				t.Fatalf("native-%s-register-topic-leading-gt-cr: err=%v reg=%+v", role, err, leadReg)
			}

			// Lone-CR session_id refused 503; lone-CR role refused 400.
			sidRef, err := parseNativeListenerRegistration(http.StatusServiceUnavailable, readFixture(t, "native-"+role+"-register-session-id-cr-503.json"))
			if err != nil || sidRef.Error == "" {
				t.Fatalf("native-%s-register-session-id-cr-503: err=%v reg=%+v", role, err, sidRef)
			}
			roleRef, err := parseNativeListenerRegistration(http.StatusBadRequest, readFixture(t, "native-"+role+"-register-role-cr-400.json"))
			if err != nil || len(roleRef.Expected) == 0 {
				t.Fatalf("native-%s-register-role-cr-400: err=%v reg=%+v", role, err, roleRef)
			}

			interests, err := parseNativeListenerInterests(readFixture(t, "native-"+role+"-interests-list.json"))
			if err != nil || len(interests) == 0 {
				t.Fatalf("native-%s-interests-list: err=%v len=%d", role, err, len(interests))
			}
			sessions, err := parseNativeListenerSessions(readFixture(t, "native-"+role+"-sessions-list.json"))
			if err != nil || len(sessions) == 0 {
				t.Fatalf("native-%s-sessions-list: err=%v len=%d", role, err, len(sessions))
			}

			for _, errFile := range []struct {
				name   string
				status int
			}{
				{"native-" + role + "-p02-bound-sid-500.json", http.StatusInternalServerError},
				{"native-" + role + "-p02-bound-mid-500.json", http.StatusInternalServerError},
				{"native-" + role + "-p02-layout-gen-500.json", http.StatusInternalServerError},
				{"native-" + role + "-p02-layout-sha-500.json", http.StatusInternalServerError},
				{"native-" + role + "-p02-layout-shamix-500.json", http.StatusInternalServerError},
				{"native-" + role + "-p02-layout-sha-dispatch-503.json", http.StatusServiceUnavailable},
				{"native-" + role + "-p02-delivery-mode-unadvertised-403.json", http.StatusForbidden},
				{"native-" + role + "-p02-delivery-mode-unreadable-403.json", http.StatusForbidden},
				{"native-" + role + "-p03-slot-d-role-get-404.json", http.StatusNotFound},
				{"native-" + role + "-p03-slot-d-role-send-404.json", http.StatusNotFound},
			} {
				le, err := parseNativeListenerError(errFile.status, readFixture(t, errFile.name))
				if err != nil {
					t.Fatalf("parse %s: %v", errFile.name, err)
				}
				if strings.Contains(errFile.name, "slot-d-role-send") && (le.Code != "role_not_kept" || le.Holder == "") {
					t.Fatalf("%s: expected role_not_kept with holder, got %+v", errFile.name, le)
				}
			}

			rawTCP, err := parseRawHTTPResponse(readFixture(t, "retry-after-bound-"+role+"-raw-tcp.http"))
			if err != nil {
				t.Fatalf("parse retry-after-bound-%s-raw-tcp.http: %v", role, err)
			}
			if rawTCP.Status != http.StatusServiceUnavailable {
				t.Fatalf("retry-after-bound-%s-raw-tcp: status=%d want 503", role, rawTCP.Status)
			}
			raVals := rawTCP.RawHeaders["Retry-After"]
			if len(raVals) != 1 || !strings.Contains(raVals[0], "\r") {
				t.Fatalf("retry-after-bound-%s-raw-tcp: expected Retry-After holding interior CR, got %q", role, raVals)
			}

			agentsV1, err := parseRefusalBody(readFixture(t, "retry-after-bound-"+role+"-agents-v1.json"))
			if err != nil || agentsV1.Code != "ENVOY_UNAVAILABLE" {
				t.Fatalf("retry-after-bound-%s-agents-v1: err=%v parsed=%+v", role, err, agentsV1)
			}
			roster, err := parseRouteRosterResponse(readFixture(t, "retry-after-bound-"+role+"-route-roster.json"))
			if err != nil || roster.Answered || roster.Reason != "unreachable" {
				t.Fatalf("retry-after-bound-%s-route-roster: err=%v parsed=%+v", role, err, roster)
			}
		}
	})

	t.Run("inventory-form-classification", func(t *testing.T) {
		target := identifierInventoryEntry{
			ID:       "r03-target",
			Field:    "path:session_id",
			Class:    "refuses",
			Status:   http.StatusBadRequest,
			Code:     "FOLLOWER_INPUT",
			Control:  &identifierInventoryControl{Form: "interior", Forms: []string{"leading", "interior", "trailing"}, WarningStatus: http.StatusNoContent},
			Ordinary: identifierInventoryOrdinary{Status: http.StatusNoContent},
		}
		entry := identifierInventoryEntry{
			ID:         "r01-sample",
			Field:      "actor.id",
			Class:      "refuses",
			Status:     http.StatusBadRequest,
			Code:       "ACTOR_KIND",
			Control:    &identifierInventoryControl{Form: "trailing", Forms: []string{"leading", "trailing"}, WarningStatus: http.StatusOK},
			Compat:     []identifierInventoryCompat{{Form: "only", Status: http.StatusBadRequest, Code: "ACTOR_KIND", Effects: []string{}, KeyStoresAnswer: true}},
			AnsweredBy: map[string]string{"interior": target.ID},
			Ordinary:   identifierInventoryOrdinary{Status: http.StatusOK},
		}
		byID := map[string]identifierInventoryEntry{target.ID: target, entry.ID: entry}

		cSpec, err := classifyIdentifierForm(entry, byID, "leading")
		if err != nil || cSpec.Class != formClassControl || cSpec.WarningStatus != http.StatusOK || cSpec.HeadStatus != http.StatusBadRequest || cSpec.HeadCode != "ACTOR_KIND" {
			t.Fatalf("control classification failed: err=%v spec=%+v", err, cSpec)
		}
		aliasSpec, err := classifyIdentifierForm(entry, byID, "lone-cr")
		if err != nil || aliasSpec.Class != formClassControl || aliasSpec.CanonicalForm != "trailing" {
			t.Fatalf("lone-cr alias classification failed: err=%v spec=%+v", err, aliasSpec)
		}
		kSpec, err := classifyIdentifierForm(entry, byID, "only")
		if err != nil || kSpec.Class != formClassCompat || kSpec.Compat == nil || !kSpec.Compat.KeyStoresAnswer || kSpec.HeadCode != "ACTOR_KIND" {
			t.Fatalf("compat classification failed: err=%v spec=%+v", err, kSpec)
		}
		aSpec, err := classifyIdentifierForm(entry, byID, "interior")
		if err != nil || aSpec.Class != formClassAnsweredBy || aSpec.WarningStatus != http.StatusNoContent || aSpec.HeadCode != "FOLLOWER_INPUT" || aSpec.RefusalField != "path:session_id" {
			t.Fatalf("answeredBy classification failed: err=%v spec=%+v", err, aSpec)
		}
		oSpec, err := classifyIdentifierForm(entry, byID, "ordinary")
		if err != nil || oSpec.Class != formClassOrdinary || oSpec.WarningStatus != http.StatusOK || oSpec.HeadStatus != http.StatusOK {
			t.Fatalf("ordinary classification failed: err=%v spec=%+v", err, oSpec)
		}
		leSpec, err := classifyIdentifierForm(entry, byID, "crlf")
		if err != nil || leSpec.Class != formClassLineEndings || leSpec.WarningStatus != 0 || leSpec.HeadStatus != 0 {
			t.Fatalf("line-endings classification failed: err=%v spec=%+v", err, leSpec)
		}
		if _, err := classifyIdentifierForm(entry, byID, "after-ref"); err == nil {
			t.Fatal("form not in entry's control/compat/answeredBy/ordinary/lf/crlf sets must fail classification")
		}
		if entry.warningBuildMode() != "reads" {
			t.Fatalf("empty warningBuild must default to reads, got %q", entry.warningBuildMode())
		}
		gotReq := requiredFormsForEntry(entry)
		wantReq := []string{"leading", "trailing", "only", "interior", "ordinary", "lf", "crlf"}
		if !slices.Equal(gotReq, wantReq) {
			t.Fatalf("requiredFormsForEntry=%v, want %v", gotReq, wantReq)
		}
	})

	// Each lone-CR form of an unread-at-base entry is a case of its own held to the ordinary status
	// on B and H, so a head that refuses one fails it; an entry of a class the harness does not know
	// registers no form.
	t.Run("unread-at-base-and-unknown-class-classification", func(t *testing.T) {
		var entry identifierInventoryEntry
		raw := `{"id":"r01-delete-unread","method":"DELETE","field":"actor.id","class":"unread-at-base","status":204,"code":"","control":null,"noControl":"B reads no body actor on this route.","compat":[],"answeredBy":{},"ordinary":{"status":204}}`
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			t.Fatal(err)
		}
		byID := map[string]identifierInventoryEntry{entry.ID: entry}
		for _, form := range identifierLoneCRForms {
			spec, err := classifyIdentifierForm(entry, byID, form)
			if err != nil || spec.Class != formClassOrdinary || spec.CanonicalForm != form || spec.WarningStatus != http.StatusNoContent || spec.HeadStatus != http.StatusNoContent || spec.HeadCode != "" {
				t.Errorf("unread-at-base form %s: err=%v spec=%+v, want an ordinary case answered 204 on every build", form, err, spec)
			}
		}
		if _, err := classifyIdentifierForm(entry, byID, "lone-cr"); err == nil {
			t.Error("an unread-at-base entry has no control form for the lone-cr alias to name")
		}
		wantReq := []string{"leading", "interior", "trailing", "only", "ordinary", "lf", "crlf"}
		if got := requiredFormsForEntry(entry); !slices.Equal(got, wantReq) {
			t.Errorf("requiredFormsForEntry=%v, want %v", got, wantReq)
		}
		for _, class := range []string{"refused-later", ""} {
			unknown := entry
			unknown.Class = class
			if _, err := classifyIdentifierForm(unknown, byID, "ordinary"); err == nil || !strings.Contains(err.Error(), strconv.Quote(class)) {
				t.Errorf("class %q: err=%v, want the class named", class, err)
			}
		}
	})

	t.Run("warning-code-and-via-decode-and-classify", func(t *testing.T) {
		var entry identifierInventoryEntry
		raw := `{"id":"r01-forbidden-control","field":"actor.id","class":"refuses","status":400,"code":"ACTOR_KIND","control":{"form":"interior","forms":["leading","interior","trailing"],"warningStatus":403,"warningCode":"ACCEPT_FORBIDDEN"},"noControl":"W and B refuse 403 ACCEPT_FORBIDDEN before storing.","ordinary":{"status":200},"via":["requireActor","parseActor"]}`
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Control == nil || entry.Control.WarningCode != "ACCEPT_FORBIDDEN" {
			t.Fatalf("control.warningCode did not decode: %+v", entry.Control)
		}
		if !slices.Equal(entry.Via, []string{"requireActor", "parseActor"}) {
			t.Fatalf("via=%v, want [requireActor parseActor]", entry.Via)
		}
		spec, err := classifyIdentifierForm(entry, map[string]identifierInventoryEntry{entry.ID: entry}, "interior")
		if err != nil || spec.Class != formClassControl || spec.WarningStatus != http.StatusForbidden || spec.WarningCode != "ACCEPT_FORBIDDEN" || spec.HeadStatus != http.StatusBadRequest || spec.HeadCode != "ACTOR_KIND" {
			t.Fatalf("warningCode classification failed: err=%v spec=%+v", err, spec)
		}
	})

	t.Run("unreachable-inventory-entry-is-not-a-request-case", func(t *testing.T) {
		var entry identifierInventoryEntry
		if err := json.Unmarshal([]byte(`{"id":"unreachable-session-branch","unreachable":true,"noControl":"Scope gates reject every caller before the branch."}`), &entry); err != nil {
			t.Fatal(err)
		}
		if !entry.Unreachable || entry.NoControl == "" {
			t.Fatal("unreachable metadata and its reason must survive inventory decoding")
		}
		for _, form := range []string{"ordinary", "lf", "crlf"} {
			if _, err := classifyIdentifierForm(entry, nil, form); err == nil {
				t.Fatalf("unreachable entry must reject request builder form %s", form)
			}
		}
	})

	t.Run("family-registration-is-init-order-independent", func(t *testing.T) {
		type stubFamily struct {
			label       string
			implemented bool
		}
		isImpl := func(f stubFamily) bool { return f.implemented }

		// Reverse init order: real family registered before core skeleton (e.g. *_clients_e2e_test.go < *_e2e_test.go).
		m := map[string]stubFamily{}
		var order []string
		order = registerIdentifierByName(m, order, "upload-clients", stubFamily{label: "real", implemented: true}, isImpl)
		order = registerIdentifierByName(m, order, "upload-clients", stubFamily{label: "skeleton", implemented: false}, isImpl)
		if !m["upload-clients"].implemented || m["upload-clients"].label != "real" {
			t.Fatalf("skeleton overwrote earlier real implementation: %+v", m["upload-clients"])
		}
		if !slices.Equal(order, []string{"upload-clients"}) {
			t.Fatalf("order=%v, want [upload-clients]", order)
		}

		// Normal init order: skeleton registered before real implementation.
		order = registerIdentifierByName(m, order, "client", stubFamily{label: "skeleton", implemented: false}, isImpl)
		order = registerIdentifierByName(m, order, "client", stubFamily{label: "real", implemented: true}, isImpl)
		if !m["client"].implemented || m["client"].label != "real" {
			t.Fatalf("real implementation did not replace skeleton: %+v", m["client"])
		}

		// Duplicate real implementation must panic instead of depending on file order.
		panicked := false
		func() {
			defer func() {
				if recover() != nil {
					panicked = true
				}
			}()
			registerIdentifierByName(m, order, "client", stubFamily{label: "second-real", implemented: true}, isImpl)
		}()
		if !panicked {
			t.Fatal("duplicate implemented family must panic")
		}
	})
}

// TestIdentifierRoutesHitNamesOnlyMethodAndRoute holds a routes-hit record to the access lines'
// methods and routes alone: a line whose path holds a lone CR and a protected token gives its
// method and route pattern, a repeated pair is one, a line other than an access line gives none,
// and an access line whose method holds anything but a method's letters gives "? ?", never the
// text.
func TestIdentifierRoutesHitNamesOnlyMethodAndRoute(t *testing.T) {
	t.Parallel()
	const token = "RHL1TOKEN"
	raw := strings.Join([]string{
		`time=2026-12-20T15:40:21.967Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} path="/api/v1/issues/K\r` + token + `" caller_kind=user caller=ada@example.test status=404`,
		`time=2026-12-20T15:40:22.001Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} path=/api/v1/issues/K-1 caller_kind=user caller=ada@example.test status=200`,
		`time=2026-12-20T15:40:22.002Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues/{key}/claim path=/api/v1/issues/K-1/claim status=409`,
		`time=2026-12-20T15:40:22.003Z level=INFO msg="dispatch: request" method=GET route=unmatched path=- status=404`,
		`time=2026-12-20T15:40:22.004Z level=WARN msg="dispatch: a write's identifier holds a lone carriage return" method=PUT route=/api/v1/other path=/x`,
		`time=2026-12-20T15:40:22.005Z level=INFO msg="dispatch: request" method="GE\rT` + token + `" route=/api/v1/issues/{key} path=/x status=400`,
		"a line the process wrote raw, " + token + "\r",
	}, "\n")
	got := identifierRoutesHit(raw)
	want := []string{"? ?", "GET /api/v1/issues/{key}", "GET unmatched", "POST /api/v1/issues/{key}/claim"}
	if !slices.Equal(got, want) {
		t.Fatalf("routes hit %q, want %q", got, want)
	}
	for _, pair := range got {
		if strings.Contains(pair, token) || strings.ContainsAny(pair, "\r\n") {
			t.Errorf("the pair %q holds text a caller wrote", pair)
		}
	}
}

// TestIdentifierInventoryBaseSaysBsAnswer holds an entry's control.base to B's answer to its form.
// A form with a base wants B's refusal it names, so a B answer that differs fails, named; every
// other control form wants W's warning-build answer, as with no base. The parser refuses a base
// for a form outside the entry's control forms, for its control.form, on an entry that is not of
// class refuses, and one that is no refusal. The inventory's two broadcast session-ids rows give B
// main's BROADCAST_INPUT refusal of the interior form, whose session id keeps its CR when trimmed.
func TestIdentifierInventoryBaseSaysBsAnswer(t *testing.T) {
	t.Parallel()
	row := func(base map[string]identifierInventoryAnswer) identifierInventoryEntry {
		return identifierInventoryEntry{ID: "r15-test", Class: entryClassRefuses, Field: "session_ids[]", Code: "BROADCAST_INPUT", Status: http.StatusBadRequest,
			Control:  &identifierInventoryControl{Form: "leading", Forms: identifierLoneCRForms, WarningStatus: http.StatusCreated, Base: base},
			Ordinary: identifierInventoryOrdinary{Status: http.StatusCreated}}
	}
	refusal := func(code string) []byte { return []byte(`{"code":"` + code + `","error":"x"}` + "\n") }
	based := row(map[string]identifierInventoryAnswer{"interior": {Status: http.StatusBadRequest, Code: "BROADCAST_INPUT"}})
	for _, tc := range []struct {
		name, form string
		entry      identifierInventoryEntry
		status     int
		body       []byte
		want       string
	}{
		{"B refuses the based form as its base says", "interior", based, http.StatusBadRequest, refusal("BROADCAST_INPUT"), ""},
		{"B accepts the based form", "interior", based, http.StatusCreated, []byte(`{"id":"b-1"}`), "status=201, want control.base 400"},
		{"B refuses the based form with another code", "interior", based, http.StatusBadRequest, refusal("INVALID_JSON"), `code="INVALID_JSON", want control.base "BROADCAST_INPUT"`},
		{"B accepts a form with no base", "leading", based, http.StatusCreated, []byte(`{"id":"b-1"}`), ""},
		{"B refuses a form with no base", "trailing", based, http.StatusBadRequest, refusal("BROADCAST_INPUT"), "status=400, want warning baseline 201"},
		{"B accepts the form of an entry with no base", "interior", row(nil), http.StatusCreated, []byte(`{"id":"b-1"}`), ""},
		{"B refuses the form of an entry with no base", "interior", row(nil), http.StatusBadRequest, refusal("BROADCAST_INPUT"), "status=400, want warning baseline 201"},
	} {
		spec, err := classifyIdentifierForm(tc.entry, nil, tc.form)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := identifierBaseAnswerProblem(spec, false, tc.status, tc.body); got != tc.want {
			t.Errorf("%s: problem %q, want %q", tc.name, got, tc.want)
		}
	}

	compat := row(map[string]identifierInventoryAnswer{"interior": {Status: http.StatusBadRequest, Code: "BROADCAST_INPUT"}})
	compat.Class = entryClassCompat
	for name, tc := range map[string]struct {
		entry identifierInventoryEntry
		want  string
	}{
		"a form outside the control forms": {row(map[string]identifierInventoryAnswer{"lf": {Status: http.StatusBadRequest, Code: "BROADCAST_INPUT"}}), `control.base names form "lf"`},
		"the control form":                 {row(map[string]identifierInventoryAnswer{"leading": {Status: http.StatusBadRequest, Code: "BROADCAST_INPUT"}}), `control.base names its control.form "leading"`},
		"an entry of another class":        {compat, `on an entry of class "compat"`},
		"W's own answer":                   {row(map[string]identifierInventoryAnswer{"interior": {Status: http.StatusCreated}}), `control.base["interior"] is 201 ""`},
		"a refusal with no code":           {row(map[string]identifierInventoryAnswer{"interior": {Status: http.StatusBadRequest}}), `control.base["interior"] is 400 ""`},
	} {
		if _, err := classifyIdentifierForm(tc.entry, nil, "trailing"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: classify err=%v, want one naming %q", name, err, tc.want)
		}
	}

	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", "identifier-inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inv identifierInventoryFile
	if err := json.Unmarshal(data, &inv); err != nil {
		t.Fatal(err)
	}
	based = identifierInventoryEntry{}
	for _, entry := range inv.Entries {
		if err := identifierInventoryBaseProblem(entry); err != nil {
			t.Error(err)
		}
		if entry.ID != "r15-post-api-v1-broadcasts-session-ids" && entry.ID != "r15-post-api-v2-broadcasts-session-ids" {
			continue
		}
		based = entry
		for _, form := range identifierLoneCRForms {
			spec, err := classifyIdentifierForm(entry, nil, form)
			if err != nil {
				t.Fatalf("%s/%s: %v", entry.ID, form, err)
			}
			want := form == "interior"
			if got := spec.Base != nil && *spec.Base == (identifierInventoryAnswer{Status: http.StatusBadRequest, Code: "BROADCAST_INPUT"}); got != want || (spec.Base != nil) != want {
				t.Errorf("%s/%s: B's answer %+v, want B main's BROADCAST_INPUT refusal only for interior", entry.ID, form, spec.Base)
			}
		}
	}
	if based.ID == "" {
		t.Fatal("the inventory holds no broadcast session-ids row")
	}
}
