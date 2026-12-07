package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// EvidenceLine is which of the broker's lines one log entry holds.
type EvidenceLine uint8

const (
	// LineOther is an entry of no line the evidence reads: another message, another port's
	// refusal, or no jsonPayload.
	LineOther EvidenceLine = iota
	// LineCall is the airlock's call line (AirlockCallMessage).
	LineCall
	// LineRefusal is the airlock's refusal line (AirlockRefusalMessage, AirlockCallerClass).
	LineRefusal
	// LineStart, LineMark and LineStop are a process's start, mark and stop lines.
	LineStart
	LineMark
	LineStop
	// LinePolicyRevision is a broker: policy revision line (PolicyRevisionMessage).
	LinePolicyRevision
	// LineHorizon is the exporter's horizon line (HorizonMessage).
	LineHorizon
)

// EvidenceEntry is what one log entry holds of the evidence: its time, which line it is, and that
// line's record. It keeps nothing else of the entry: no path, query, header, body, reason, person
// or value of the line, and none of Cloud Logging's own members beside the time.
type EvidenceEntry struct {
	// Index is the entry's place in the file, from 0.
	Index int
	// Time is the entry's timestamp, the time Cloud Logging gave the line.
	Time time.Time
	Line EvidenceLine
	// Grant is a call or refusal line's grant, "" for a call no grant was proved for: the line's
	// grant attribute, or the grant of its caller.
	Grant string
	// Call is a call or refusal line's member judge_evidence, nil for a line with none.
	Call *CallEvidence
	// Process is a start, mark or stop line's member judge_evidence.
	Process *ProcessEvidence
	// Horizon is a horizon line's attributes.
	Horizon *HorizonLine
	// Revision is the identity a policy revision line names.
	Revision *PolicyIdentity
}

// The schemas of an entry: its head, read first for its time and which line it is, then the
// payload of that line.
type (
	entryHead struct {
		Timestamp time.Time    `json:"timestamp" form:"entry-time"`
		Payload   *payloadHead `json:"jsonPayload,omitempty"`
	}
	payloadHead struct {
		Message     string `json:"message,omitempty" form:"line-word"`
		CallerClass string `json:"caller_class,omitempty" form:"line-word"`
	}
	callEntry struct {
		Payload callPayload `json:"jsonPayload"`
	}
	callPayload struct {
		Grant    string        `json:"grant,omitempty" form:"uuid-or-empty"`
		Evidence *CallEvidence `json:"judge_evidence,omitempty"`
	}
	refusalEntry struct {
		Payload refusalPayload `json:"jsonPayload"`
	}
	refusalPayload struct {
		Caller   string        `json:"caller,omitempty" form:"airlock-caller"`
		Evidence *CallEvidence `json:"judge_evidence,omitempty"`
	}
	processEntry struct {
		Payload processPayload `json:"jsonPayload"`
	}
	processPayload struct {
		Evidence ProcessEvidence `json:"judge_evidence"`
	}
	revisionEntry struct {
		Payload revisionPayload `json:"jsonPayload"`
	}
	revisionPayload struct {
		Identity string `json:"identity" form:"identity"`
	}
	horizonEntry struct {
		Payload HorizonLine `json:"jsonPayload"`
	}
	// headIdentity is policy.HeadIdentity's nine members, as policy.ParseHeadIdentity reads them.
	headIdentity struct {
		IdentityVersion     int        `json:"identity_version" form:"identity-version"`
		Revision            string     `json:"revision" form:"decimal"`
		SnapshotDigest      string     `json:"snapshot_digest" form:"sha256"`
		ProfileGeneration   string     `json:"profile_generation" form:"decimal"`
		ProfileFileDigest   string     `json:"profile_file_digest" form:"hex64-or-empty"`
		ConfigurationDigest string     `json:"configuration_digest" form:"sha256"`
		DescriptorVersion   int        `json:"descriptor_version" form:"descriptor-version"`
		ValidatedRevision   *string    `json:"validated_revision" form:"decimal"`
		ValidatedAt         *time.Time `json:"validated_at" form:"utc-time"`
	}
)

// An entry and its payload hold Cloud Logging's members and the line's other attributes beside the
// ones read; HorizonLine is the attributes of its line among its handler's.
func (*entryHead) evidenceOpen()       {}
func (*payloadHead) evidenceOpen()     {}
func (*callEntry) evidenceOpen()       {}
func (*callPayload) evidenceOpen()     {}
func (*refusalEntry) evidenceOpen()    {}
func (*refusalPayload) evidenceOpen()  {}
func (*processEntry) evidenceOpen()    {}
func (*processPayload) evidenceOpen()  {}
func (*revisionEntry) evidenceOpen()   {}
func (*revisionPayload) evidenceOpen() {}
func (*horizonEntry) evidenceOpen()    {}
func (*HorizonLine) evidenceOpen()     {}

func (h headIdentity) checkEvidence() string {
	if (h.ValidatedRevision == nil) != (h.ValidatedAt == nil) {
		return "validated_revision and validated_at are not both null or both set"
	}
	return ""
}

var (
	entryHeadSchema    = compileEvidence(reflect.TypeFor[entryHead]())
	callEntrySchema    = compileEvidence(reflect.TypeFor[callEntry]())
	refusalEntrySchema = compileEvidence(reflect.TypeFor[refusalEntry]())
	processEntrySchema = compileEvidence(reflect.TypeFor[processEntry]())
	revisionSchema     = compileEvidence(reflect.TypeFor[revisionEntry]())
	horizonEntrySchema = compileEvidence(reflect.TypeFor[horizonEntry]())
	headIdentitySchema = compileEvidence(reflect.TypeFor[headIdentity]())
)

// ReadEvidenceEntries reads the broker's log entries as `gcloud logging read --format=json` writes
// them, one JSON array of entries, and hands visit each entry's evidence in the file's order
// (EvidenceEntry): the entry's timestamp, and, by its jsonPayload.message, the call and refusal
// lines' judge_evidence and grant, the start, mark and stop lines' judge_evidence, a policy
// revision line's identity and a horizon line's attributes. An entry is read whole before visit
// gets it; the entry's other members, and each line's other attributes, are read past and kept
// nowhere. A member of an evidence record outside its form, the redactor's shapes among them, a
// member named twice or in another case, and an entry or a file that is no JSON of that shape are
// an *EvidenceFormError; a read of input that fails is that error, wrapped; and visit's error ends
// the read and is returned.
func ReadEvidenceEntries(input io.Reader, visit func(EvidenceEntry) error) error {
	dec := json.NewDecoder(input)
	if tok, err := dec.Token(); err != nil {
		return entriesError(err)
	} else if tok != json.Delim('[') {
		return &EvidenceFormError{Record: "log entries", Code: "no JSON array"}
	}
	for index := 0; dec.More(); index++ {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return entriesError(err)
		}
		entry, err := readEvidenceEntry(index, raw)
		if err != nil {
			return err
		}
		if err := visit(entry); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return entriesError(err)
	}
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return entriesError(err)
		}
		return &EvidenceFormError{Record: "log entries", Code: "data after the array"}
	}
	return nil
}

// entriesError is a read's failure: the input is no JSON, which is a form failure, or the reader
// failed, which is no fault of the input's form.
func entriesError(err error) error {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) || errors.Is(err, io.ErrUnexpectedEOF) || err == io.EOF {
		return &EvidenceFormError{Record: "log entries", Code: "json"}
	}
	return fmt.Errorf("audit evidence: reading the log entries: %w", err)
}

func readEvidenceEntry(index int, raw []byte) (EvidenceEntry, error) {
	record := fmt.Sprintf("log entry %d", index)
	var head entryHead
	if err := decodeEvidenceObject(raw, entryHeadSchema, &head, record, ""); err != nil {
		return EvidenceEntry{}, err
	}
	entry := EvidenceEntry{Index: index, Time: head.Timestamp}
	if head.Payload == nil {
		return entry, nil
	}
	var err *EvidenceFormError
	switch head.Payload.Message {
	case AirlockCallMessage:
		var line callEntry
		err = decodeEvidenceObject(raw, callEntrySchema, &line, record, "")
		entry.Line, entry.Grant, entry.Call = LineCall, line.Payload.Grant, line.Payload.Evidence
	case AirlockRefusalMessage:
		if head.Payload.CallerClass != AirlockCallerClass {
			return entry, nil
		}
		var line refusalEntry
		err = decodeEvidenceObject(raw, refusalEntrySchema, &line, record, "")
		entry.Line, entry.Grant, entry.Call = LineRefusal, line.Payload.Caller, line.Payload.Evidence
	case EvidenceStartMessage, EvidenceMarkMessage, EvidenceStopMessage:
		var line processEntry
		err = decodeEvidenceObject(raw, processEntrySchema, &line, record, "")
		switch entry.Line = LineMark; head.Payload.Message {
		case EvidenceStartMessage:
			entry.Line = LineStart
		case EvidenceStopMessage:
			entry.Line = LineStop
		}
		entry.Process = &line.Payload.Evidence
		if err == nil && entry.Line == LineStart && entry.Process.Seq != 0 {
			err = &EvidenceFormError{Record: record, Path: "jsonPayload.judge_evidence.seq", Code: "a start line's seq is not 0"}
		}
	case PolicyRevisionMessage:
		var line revisionEntry
		if err = decodeEvidenceObject(raw, revisionSchema, &line, record, ""); err == nil {
			var identity headIdentity
			err = decodeEvidenceObject([]byte(line.Payload.Identity), headIdentitySchema, &identity, record, "jsonPayload.identity")
			entry.Revision = &PolicyIdentity{Revision: identity.Revision, SnapshotDigest: identity.SnapshotDigest,
				ProfileGeneration: identity.ProfileGeneration, ProfileFileDigest: identity.ProfileFileDigest,
				ConfigurationDigest: identity.ConfigurationDigest, DescriptorVersion: identity.DescriptorVersion}
		}
		entry.Line = LinePolicyRevision
	case HorizonMessage:
		var line horizonEntry
		err = decodeEvidenceObject(raw, horizonEntrySchema, &line, record, "")
		entry.Line, entry.Horizon = LineHorizon, &line.Payload
	default:
		return entry, nil
	}
	if err != nil {
		return EvidenceEntry{}, err
	}
	return entry, nil
}

// ListedObject is one object of a flat `gcloud storage ls` listing: its bucket and its name.
type ListedObject struct {
	Bucket, Name string
}

// ParseListingLine reads one line of the flat listing `gcloud storage ls 'gs://<bucket>/audit/v1/**'`
// writes (listing.txt): one object's URL, gs://, the bucket and "/" and the object's name, with no
// other text. A bucket is GCS's bucket name (3 to 63 lowercase letters, digits, hyphens and
// underscores, or dotted components of 63 at most and 222 in all, starting and ending with a
// letter or a digit); a name is 1 to 1,024 bytes of UTF-8 with no control character. A line that
// is no such URL is an *EvidenceFormError: an empty line, the bucket alone, and a prefix, which a
// listing that is not flat writes as a name ending in "/", or with a --recursive listing's ":", as
// its header. It reads a URL's syntax alone, and which objects of the archive a name is is its
// reader's (auditexport).
func ParseListingLine(line string) (ListedObject, error) {
	refuse := &EvidenceFormError{Record: "listing.txt", Code: "no gs:// object URL"}
	rest, ok := strings.CutPrefix(line, "gs://")
	if !ok {
		return ListedObject{}, refuse
	}
	bucket, name, ok := strings.Cut(rest, "/")
	switch {
	case !ok, !validBucket(bucket), name == "", len(name) > 1024, !utf8.ValidString(name),
		strings.ContainsFunc(name, unicode.IsControl), name == "." || name == "..",
		strings.HasSuffix(name, "/"), name == ":" || strings.HasSuffix(name, "/:"):
		return ListedObject{}, refuse
	}
	return ListedObject{Bucket: bucket, Name: name}, nil
}

// validBucket is GCS's rule for a bucket's name.
func validBucket(bucket string) bool {
	if len(bucket) < 3 || len(bucket) > 222 || !strings.Contains(bucket, ".") && len(bucket) > 63 {
		return false
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	if !alnum(bucket[0]) || !alnum(bucket[len(bucket)-1]) {
		return false
	}
	for component := range strings.SplitSeq(bucket, ".") {
		if component == "" || len(component) > 63 {
			return false
		}
		for i := range len(component) {
			if c := component[i]; !alnum(c) && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}
