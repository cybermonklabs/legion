package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// evidenceRow is the v1 projection of one row of kind, as the archive holds it: its request the
// fixture request, its grant grantID ("" for none), its detail and facts, through the span source
// the projection tests share with pieces of piece bytes.
func evidenceRow(t *testing.T, kind Kind, grantID string, detail, facts json.RawMessage, piece int) []byte {
	t.Helper()
	quote := func(s string) json.RawMessage {
		raw, _ := json.Marshal(s)
		return raw
	}
	fields := map[ProjectionSegment]json.RawMessage{
		SegmentXactID: quote("7"), SegmentKind: quote(string(kind)), SegmentEnrollmentID: quote(fixtureIncarnation),
		SegmentRequestID: quote(fixtureRequest), SegmentActor: quote("broker:test"), SegmentDetail: detail, SegmentFacts: facts,
	}
	if grantID != "" {
		fields[SegmentGrantID] = quote(grantID)
	}
	return streamFixture(t, memoryFixture(t, fields, piece, 4), Redactor{}, 64<<10, 0)
}

// scanWithCapture is the scan of a document of no row with an evidence capture begun at its root:
// open, the root object read as a request.granted detail, whose keys the capture reads and whose
// other members it skips; closed, as a grant record, which fails at its first unknown key and then
// counts containers to the end.
func scanWithCapture(input io.Reader, open bool) error {
	capture := &evidenceCapture{}
	if open {
		var dst GrantedEvidence
		capture.decoder.begin("oracle", grantedSchema, reflect.ValueOf(&dst).Elem(), "")
	} else {
		var dst GrantEvidence
		capture.decoder.begin("oracle", compileEvidence(reflect.TypeFor[GrantEvidence]()), reflect.ValueOf(&dst).Elem(), "")
	}
	return scanProjectionJSON(input, nil, capture)
}

// sameScan fails t unless the scan with the capture answered as the one with none: both nil, or
// the same JSONStreamError at the same byte.
func sameScan(t *testing.T, what string, without, with error) {
	t.Helper()
	var a, b *JSONStreamError
	switch {
	case without == nil && with == nil:
	case errors.As(without, &a) && errors.As(with, &b) && *a == *b:
	default:
		t.Fatalf("%s: the scan with no capture answered %v and with one %v", what, without, with)
	}
}

// inspectBoth is InspectProjectionJSON of input, failing t unless InspectProjectionEvidence of the
// same bytes answers the same root and the same error.
func inspectBoth(t *testing.T, version uint32, input func() io.Reader) (ProjectionRoot, error) {
	t.Helper()
	root, err := InspectProjectionJSON(version, input())
	captured, evidence, capturedErr := InspectProjectionEvidence(version, input())
	var a, b *JSONStreamError
	var p, q *ProjectionError
	switch {
	case err == nil && capturedErr == nil && root == captured:
	case errors.As(err, &a) && errors.As(capturedErr, &b) && *a == *b && evidence == (RowEvidence{}):
	case errors.As(err, &p) && errors.As(capturedErr, &q) && *p == *q && evidence == (RowEvidence{}):
	default:
		t.Fatalf("InspectProjectionJSON answered %+v, %v and InspectProjectionEvidence %+v, %v", root, err, captured, capturedErr)
	}
	return root, err
}

// bigText is caller text of about n bytes that every escape of a projection and every UTF-8 width
// lands in: a cut inside any of them is a cut a fragment or a read can make.
func bigText(n int) string {
	const unit = "plain 雪🙂\n<&>\"\\\u2028\x01é tail "
	return strings.Repeat(unit, n/len(unit)+1)
}

// TestTheCaptureReadsALargeRowInEveryPiece projects a judged grant's request.granted row, its
// request.judged row and its release's grant.used row, each beside multi-MiB text of the caller's
// and the model's in members the evidence does not read (the detail's own detail, reasons, raw
// answers, a command, the frozen facts), and reads each through an ordinary reader and through
// readers that cut it into pieces of 1 and 7 bytes, inside every UTF-8 sequence and every escape:
// each read gives the same evidence, the producer's records whole. The same row with a byte
// flipped in its JSON, or cut short, is refused as the scan with no capture refuses it.
func TestTheCaptureReadsALargeRowInEveryPiece(t *testing.T) {
	t.Parallel()
	big := bigText(3 << 20)
	facts, _ := json.Marshal(map[string]any{"reason": big, "session": "s-1"})
	granted, _ := json.Marshal(map[string]any{"detail": big, "policy_revision": "42", "record_id": fixtureHex, "scope_digest": fixtureHex,
		"judge_evidence": fixtureGrantEvidence()})
	judged, _ := json.Marshal(map[string]any{"applied": true, "asked": true, "model": "acme-model-1&2", "reason": big, "raw_answer": big,
		"calls": []any{map[string]any{"key": "ACME_GITHUB_READ", "verdict": "granted", "reason": big},
			map[string]any{"key": "DATADOG_DISPATCH_RUM_READ", "verdict": "person", "reason": "x", "error": big}},
		"checks": []any{map[string]any{"check": "lifetime", "passed": true}}})
	used, _ := json.Marshal(map[string]any{"airlock": true, "incarnation": fixtureIncarnation, "names": []string{"ACME_GITHUB_READ"},
		"reason": big, "command": []string{"curl", big}, "values": []any{map[string]any{"name": "DATADOG_DISPATCH_RUM_READ", "value_version": "2"}}})
	wantGrant := fixtureGrantEvidence()
	for _, row := range []struct {
		name string
		kind Kind
		raw  json.RawMessage
		want RowEvidence
	}{
		{"request.granted", KindRequestGranted, granted, RowEvidence{Kind: KindRequestGranted, RequestID: fixtureRequest, GrantID: fixtureGrant,
			Granted: &GrantedEvidence{PolicyRevision: "42", Evidence: &wantGrant}}},
		{"request.judged", KindRequestJudged, judged, RowEvidence{Kind: KindRequestJudged, RequestID: fixtureRequest, GrantID: fixtureGrant,
			Judged: &JudgedProvenance{Applied: AppliedTrue, Calls: []JudgedCallVerdict{{"ACME_GITHUB_READ", CallGranted}, {"DATADOG_DISPATCH_RUM_READ", CallPerson}}}}},
		{"grant.used", KindGrantUsed, used, RowEvidence{Kind: KindGrantUsed, RequestID: fixtureRequest, GrantID: fixtureGrant,
			Release: &ReleaseEvidence{Airlock: true, Incarnation: fixtureIncarnation, Values: []ReleasedValue{{"DATADOG_DISPATCH_RUM_READ", "2"}}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			projected := evidenceRow(t, row.kind, fixtureGrant, row.raw, facts, 256<<10)
			if len(projected) < 6<<20 || !bytes.Contains(projected, []byte(`\u2028`)) || !bytes.Contains(projected, []byte(`\u003c`)) ||
				!bytes.Contains(projected, []byte("🙂")) || !utf8.Valid(projected) {
				t.Fatalf("the row of %d bytes does not hold the text every cut lands in", len(projected))
			}
			for _, size := range []int{len(projected), 1, 7} {
				root, got, err := InspectProjectionEvidence(ProjectionVersion1, shortJSONReader{bytes.NewReader(projected), size})
				if err != nil || got.Err() != nil || root.AuditID != fixtureIdentity().AuditID {
					t.Fatalf("pieces of %d bytes: %v, %v", size, err, got.Err())
				}
				if !reflect.DeepEqual(got, row.want) {
					t.Fatalf("pieces of %d bytes read %s", size, mustJSON(got))
				}
			}
			for name, broken := range map[string][]byte{
				"a byte flipped": bytes.Replace(projected, []byte(`"judge_evidence":{`), []byte(`"judge_evidence"{`), 1),
				"cut short":      projected[:len(projected)-2],
				"a raw newline":  bytes.Replace(projected, []byte(`\n`), []byte("\n"), 1),
			} {
				if bytes.Equal(broken, projected) {
					continue
				}
				_, err := inspectBoth(t, ProjectionVersion1, func() io.Reader { return shortJSONReader{bytes.NewReader(broken), 7} })
				if err == nil {
					t.Errorf("%s: the row was read", name)
				}
			}
		})
	}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// TestAFormFailureWaitsForTheWholeRow: a row whose evidence is outside its form scans as JSON to
// its end, so its verifier goes on to its hash and identity, and the failure is the row's
// evidence's to answer; the same row cut short answers the scan's error, never the form's.
func TestAFormFailureWaitsForTheWholeRow(t *testing.T) {
	t.Parallel()
	doc := grantRecordDoc(t)
	doc["issue_key"] = "acme-1"
	row := grantedRow(t, doc)
	root, evidence, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(row))
	if err != nil || root.Cursor().XactID != 7 || evidence.Err() == nil {
		t.Fatalf("root %+v, %v, %v", root, err, evidence.Err())
	}
	_, evidence, err = InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(row[:len(row)-1]))
	var stream *JSONStreamError
	if !errors.As(err, &stream) || stream.Code != "truncated" || evidence != (RowEvidence{}) {
		t.Fatalf("a cut row answered %v with evidence %+v", err, evidence)
	}
}

// TestARowOfNoEvidenceKindHoldsNone: the capture reads the detail of the three kinds alone, and a
// row of any other kind, whatever its detail holds, has no evidence and no failure.
func TestARowOfNoEvidenceKindHoldsNone(t *testing.T) {
	t.Parallel()
	detail, _ := json.Marshal(map[string]any{"judge_evidence": map[string]any{"version": "not a version"}, "detail": "x"})
	for _, kind := range []Kind{KindRequestDenied, KindRequestCreated, "legacy.kind", Kind(strings.Repeat("k", 200))} {
		_, evidence, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(evidenceRow(t, kind, fixtureGrant, detail, nil, 64)))
		if err != nil || evidence != (RowEvidence{}) {
			t.Errorf("a %.20s row: %+v, %v", kind, evidence, err)
		}
	}
	for _, row := range []struct {
		name string
		kind Kind
		raw  json.RawMessage
		want RowEvidence
	}{
		{"a release before the evidence", KindGrantUsed, json.RawMessage(`{"names":["X"],"reason":"r"}`),
			RowEvidence{Kind: KindGrantUsed, RequestID: fixtureRequest, GrantID: fixtureGrant, Release: &ReleaseEvidence{}}},
		{"a grant with no member", KindRequestGranted, json.RawMessage(`{"detail":"","record_id":"r"}`),
			RowEvidence{Kind: KindRequestGranted, RequestID: fixtureRequest, GrantID: fixtureGrant, Granted: &GrantedEvidence{}}},
		{"a run that asked no model", KindRequestJudged, json.RawMessage(`{"asked":false,"checks":null}`),
			RowEvidence{Kind: KindRequestJudged, RequestID: fixtureRequest, GrantID: fixtureGrant, Judged: &JudgedProvenance{}}},
		{"a detail that is no object", KindRequestGranted, json.RawMessage(`"legacy text"`),
			RowEvidence{Kind: KindRequestGranted, RequestID: fixtureRequest, GrantID: fixtureGrant}},
	} {
		_, evidence, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(evidenceRow(t, row.kind, fixtureGrant, row.raw, nil, 64)))
		if err != nil || !reflect.DeepEqual(evidence, row.want) {
			t.Errorf("%s: %s, %v", row.name, mustJSON(evidence), err)
		}
	}
	for _, applied := range []struct {
		raw  string
		want Applied
	}{{`false`, AppliedFalse}, {`true`, AppliedTrue}, {`"unknown"`, AppliedUnknown}} {
		_, evidence, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(evidenceRow(t, KindRequestJudged, "",
			json.RawMessage(`{"applied":`+applied.raw+`}`), nil, 64)))
		if err != nil || evidence.Judged == nil || evidence.Judged.Applied != applied.want || evidence.GrantID != "" {
			t.Errorf("applied %s read as %s, %v", applied.raw, mustJSON(evidence), err)
		}
	}
	_, evidence, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(evidenceRow(t, KindGrantUsed, "", json.RawMessage(`{}`), nil, 64)))
	if err != nil || evidence.Err() == nil {
		t.Errorf("a release of no grant read as %s, %v", mustJSON(evidence), err)
	}
}
