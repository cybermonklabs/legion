package audit

import (
	"encoding/json"
	"io"
	"reflect"
)

// RowEvidence is what one archived row holds of the evidence the projector reads (R13): for a
// request.granted row the grant's policy revision and its judge_evidence, for a request.judged row
// what the broker applied of the judge's verdict and each call's word, for a grant.used row the
// release's incarnation and values, each with the row's request and grant. A row of any other
// kind holds none. It keeps nothing else of the row: no reason, command, raw answer, person, path
// or value, whatever the row holds beside these members.
type RowEvidence struct {
	// Kind is KindRequestGranted, KindRequestJudged or KindGrantUsed, and "" for a row of any other
	// kind, which holds no evidence.
	Kind Kind
	// RequestID is the row's request, and GrantID its grant, "" for a request.judged row of none.
	RequestID, GrantID string
	// Granted, Judged and Release are the row's detail, the one of its kind; nil for a detail that
	// is no JSON object.
	Granted *GrantedEvidence
	Judged  *JudgedProvenance
	Release *ReleaseEvidence
	// form is the row's first member outside the schema, nil for none.
	form *EvidenceFormError
}

// Err is the row's first member outside the schema of version 1, an *EvidenceFormError, and nil
// for a row whose evidence is all in its form. A row with such a member holds no evidence: Granted,
// Judged and Release are nil.
func (e RowEvidence) Err() error {
	if e.form == nil {
		return nil
	}
	return e.form
}

// GrantedEvidence is what a request.granted row's detail holds of the evidence: the committed
// policy revision the grant was decided under, absent for none (RequestDecisionDetail), and its
// judge_evidence, nil for a row with none.
type GrantedEvidence struct {
	PolicyRevision string         `json:"policy_revision,omitempty" form:"decimal"`
	Evidence       *GrantEvidence `json:"judge_evidence,omitempty"`
}

// JudgedProvenance is what a request.judged row's detail holds of who decided: what the broker
// applied of the verdict (Judged.Applied: absent, false, true or unknown), and each key's call and
// what it did, nil for a run that asked the model nothing.
type JudgedProvenance struct {
	Applied Applied             `json:"applied,omitzero" form:"applied"`
	Calls   []JudgedCallVerdict `json:"calls,omitzero"`
}

// JudgedCallVerdict is one key's model call of a request.judged row: the key and what the call
// did (JudgedCall's Key and Verdict).
type JudgedCallVerdict struct {
	Key     string      `json:"key" form:"policy-name"`
	Verdict CallVerdict `json:"verdict" form:"call-verdict"`
}

// ReleaseEvidence is what a grant.used row's detail holds of the evidence: whether the airlock
// made the release, the incarnation of the process that made it, and each released name's value
// version, each absent for a release that wrote none.
type ReleaseEvidence struct {
	Airlock     bool            `json:"airlock,omitempty" form:"bool"`
	Incarnation string          `json:"incarnation,omitempty" form:"uuid"`
	Values      []ReleasedValue `json:"values,omitempty"`
}

func (*GrantedEvidence) evidenceOpen()   {}
func (*JudgedProvenance) evidenceOpen()  {}
func (*JudgedCallVerdict) evidenceOpen() {}
func (*ReleaseEvidence) evidenceOpen()   {}

func (r ReleaseEvidence) checkEvidence() string {
	seen := make(map[string]bool, len(r.Values))
	for _, value := range r.Values {
		if seen[value.Name] {
			return "name repeated"
		}
		seen[value.Name] = true
	}
	return ""
}

// The schema of each kind's detail.
var (
	grantedSchema = compileEvidence(reflect.TypeFor[GrantedEvidence]())
	judgedSchema  = compileEvidence(reflect.TypeFor[JudgedProvenance]())
	releaseSchema = compileEvidence(reflect.TypeFor[ReleaseEvidence]())
)

// InspectProjectionEvidence is InspectProjectionJSON with the evidence capture on: the one scan
// validates the whole row as InspectProjectionJSON does, with the same acceptance and the same
// errors, and on the way keeps the row's evidence (RowEvidence). It keeps the kind, the request
// and the grant of the row, and of its detail only the members of its kind's schema, each up to
// the bound of its form: a value of any other member, a huge one among them, passes through the
// scanner's fixed buffers and nothing of it is kept, and so does every value of the facts. A
// member outside its form is no error of the scan: it is the row's RowEvidence.Err, which a
// reader reads once the archive verifier has verified the whole row, so a row's hash and its
// identity are checked before its evidence is read. On an error the RowEvidence is the zero one.
func InspectProjectionEvidence(version uint32, input io.Reader) (ProjectionRoot, RowEvidence, error) {
	if version != ProjectionVersion1 {
		return ProjectionRoot{}, RowEvidence{}, &ProjectionError{Code: "version"}
	}
	var root rootInspector
	capture := &evidenceCapture{row: &rowCapture{}}
	if err := scanProjectionJSON(input, &root, capture); err != nil {
		return ProjectionRoot{}, RowEvidence{}, err
	}
	return root.root, capture.row.result(&capture.decoder), nil
}

// maxEvidenceToken is the most bytes of one key or of one scalar of a bounded form the capture
// keeps: the largest such form's raw bound (evidenceNode.rawBound) and room for the kind and ids
// of a row's header.
const maxEvidenceToken = 2 + 6*maxIdentityBytes

// evidenceCapture is the scanner's optional capture (scanProjectionJSON): the decoder of one
// schema, fed the scanner's events, one fixed buffer for the key or the scalar of a bounded form
// it keeps, and one that grows for the scalar of an unbounded form, which holds that member's
// bytes alone. For a projection row (row) it starts at the detail of a row of an evidence kind;
// for a JSON object alone (decodeEvidenceObject) the decoder has begun at the root.
type evidenceCapture struct {
	decoder evidenceDecoder
	buf     [maxEvidenceToken]byte
	long    []byte
	// keeping is whether the scanner's capture holds the key or the scalar under way, and
	// growing whether that is a scalar of an unbounded form, held in long.
	keeping, growing bool
	row              *rowCapture
}

// startKey and endKey wrap the scan of one object key.
func (c *evidenceCapture) startKey(s *jsonStreamScanner) {
	if n := c.decoder.keyBound(); n > 0 {
		s.startCapture(c.buf[:0:n])
		c.keeping = true
	}
}

func (c *evidenceCapture) endKey(s *jsonStreamScanner) {
	if !c.keeping {
		return
	}
	c.keeping = false
	token, overflow := s.endCapture()
	var name string
	whole := !overflow && json.Unmarshal(token, &name) == nil
	c.decoder.key(name, whole)
}

// startValue and endValue wrap the scan of one value whose first byte is b: an object or an
// array is open after it, and a scalar is whole.
func (c *evidenceCapture) startValue(s *jsonStreamScanner, b byte) {
	switch n := c.decoder.value(b); {
	case n == unboundedScalar:
		if c.long == nil {
			c.long = make([]byte, 0, 64)
		}
		s.startGrowingCapture(c.long[:0])
		c.keeping, c.growing = true, true
	case n > 0:
		s.startCapture(c.buf[:0:n])
		c.keeping = true
	}
}

func (c *evidenceCapture) endValue(s *jsonStreamScanner) {
	if !c.keeping {
		return
	}
	c.keeping = false
	token, overflow := s.endCapture()
	c.decoder.scalar(token, !overflow)
	if c.growing {
		// Keep what the value grew long to, for the next one; scalar has copied its text.
		c.long, c.growing = token[:0], false
	}
}

// end is the end of an object or an array below the root inspector's root.
func (c *evidenceCapture) end() { c.decoder.end() }

// rowCapture is what the capture reads of a projection row's root fields, before and beside its
// detail.
type rowCapture struct {
	evidence RowEvidence
	// header is the root field whose string the scanner's capture holds, -1 for none.
	header  int
	granted GrantedEvidence
	judged  JudgedProvenance
	release ReleaseEvidence
	began   bool
}

// The root fields of v1 the capture reads (projectionV1Fields).
const (
	fieldKind      = 4
	fieldRequestID = 6
	fieldGrantID   = 7
	fieldDetail    = 9
)

// rootValue is the start of root field field's value, whose first byte is b.
func (c *evidenceCapture) rootValue(s *jsonStreamScanner, field int, b byte) {
	r := c.row
	if r == nil {
		return
	}
	r.header = -1
	switch field {
	case fieldKind:
		if b == '"' {
			s.startCapture(c.buf[: 0 : 2+6*len(KindRequestGranted)])
			r.header = field
		}
	case fieldRequestID, fieldGrantID:
		switch {
		case r.evidence.Kind == "":
		case b == '"':
			s.startCapture(c.buf[: 0 : 2+6*36])
			r.header = field
		case field == fieldRequestID || r.evidence.Kind != KindRequestJudged:
			r.failHeader(field)
		}
	case fieldDetail:
		var schema *evidenceNode
		var dst reflect.Value
		switch r.evidence.Kind {
		case KindRequestGranted:
			schema, dst = grantedSchema, reflect.ValueOf(&r.granted).Elem()
		case KindRequestJudged:
			schema, dst = judgedSchema, reflect.ValueOf(&r.judged).Elem()
		case KindGrantUsed:
			schema, dst = releaseSchema, reflect.ValueOf(&r.release).Elem()
		}
		if schema != nil && b == '{' && r.evidence.form == nil {
			c.decoder.begin(string(r.evidence.Kind), schema, dst, "detail")
			r.began = true
		}
	}
}

// rootValueDone is the end of root field field's value.
func (c *evidenceCapture) rootValueDone(s *jsonStreamScanner, field int) {
	r := c.row
	if r == nil || r.header != field {
		return
	}
	r.header = -1
	token, overflow := s.endCapture()
	var text string
	if overflow || json.Unmarshal(token, &text) != nil {
		if field != fieldKind {
			r.failHeader(field)
		}
		return
	}
	switch field {
	case fieldKind:
		switch kind := Kind(text); kind {
		case KindRequestGranted, KindRequestJudged, KindGrantUsed:
			r.evidence.Kind = kind
		}
	case fieldRequestID, fieldGrantID:
		if knownShapes(text) != text || !validUUID(text) {
			r.failHeader(field)
			return
		}
		if field == fieldRequestID {
			r.evidence.RequestID = text
		} else {
			r.evidence.GrantID = text
		}
	}
}

func (r *rowCapture) failHeader(field int) {
	if r.evidence.form == nil {
		r.evidence.form = &EvidenceFormError{Record: string(r.evidence.Kind), Path: projectionV1Fields[field], Code: "form"}
	}
}

// result is the row's evidence once the scan has ended with no error.
func (r *rowCapture) result(d *evidenceDecoder) RowEvidence {
	e := r.evidence
	switch {
	case e.form != nil:
	case d.failed != nil:
		e.form = d.failed
	case !r.began:
	case e.Kind == KindRequestGranted:
		e.Granted = &r.granted
	case e.Kind == KindRequestJudged:
		e.Judged = &r.judged
	case e.Kind == KindGrantUsed:
		e.Release = &r.release
	}
	if e.form != nil {
		e.Granted, e.Judged, e.Release = nil, nil, nil
	}
	return e
}
