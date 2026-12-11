package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// The fixed values of the evidence fixtures: none is a real id, digest or name.
const (
	fixtureGrant       = "00000000-0000-4000-8000-000000000002"
	fixtureRequest     = "00000000-0000-4000-8000-000000000003"
	fixtureIncarnation = "00000000-0000-4000-8000-000000000004"
	fixtureHex         = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fixtureDigest      = "sha256:" + fixtureHex
)

func fixturePolicy() PolicyIdentity {
	return PolicyIdentity{Revision: "42", SnapshotDigest: fixtureDigest, ProfileGeneration: "3", ProfileFileDigest: fixtureHex,
		ConfigurationDigest: fixtureDigest, DescriptorVersion: 1}
}

// fixtureGrantEvidence is a judged grant of two names: one the judge decided, of a target kind, and
// one the session got at once, of none.
func fixtureGrantEvidence() GrantEvidence {
	return GrantEvidence{Version: 1, GrantID: fixtureGrant, RequestID: fixtureRequest, Policy: fixturePolicy(), ScopeDigest: fixtureHex,
		IssueKey: "ACME-1", Model: "acme-model-1&2", PromptDigest: fixtureDigest, Names: []NameEvidence{
			{Name: "ACME_GITHUB_READ", DecidedBy: DecidedByJudge, Delivery: DeliveryAirlock, Fingerprint: fixtureHex,
				TargetKind: "github-repository", TargetResources: TargetResources{"acme/app"}},
			{Name: "DATADOG_DISPATCH_RUM_READ", DecidedBy: DecidedByAutomatic, Delivery: DeliveryReleased},
		}}
}

// fixtureTwoRepositoryGrant is the fixture grant whose judged name's GitHub target names two
// repositories of one account, one entry of target_resources for each.
func fixtureTwoRepositoryGrant() GrantEvidence {
	grant := fixtureGrantEvidence()
	grant.Names[0].TargetResources = TargetResources{"acme/app", "acme/lib"}
	return grant
}

func fixtureCallEvidence() CallEvidence {
	return CallEvidence{Version: 1, Incarnation: fixtureIncarnation, Seq: 7, GrantID: fixtureGrant, Name: "ACME_GITHUB_READ",
		Fingerprint: fixtureHex, Policy: fixturePolicy(), GrantRevision: "41", TargetKind: "github-repository", TargetResources: TargetResources{"acme/app"},
		ResolvedResource: "acme/app", Method: MethodGet, Host: "api.github.com",
		Allow:         &AllowRow{Method: "GET", Host: "API.GitHub.com", PathPrefix: "/repos/acme/app/"},
		ConfinedRoute: "api.github.com/repos/{}/{}", Outcome: OutcomeRefused, Code: "TARGET_MISMATCH", Status: 403, UpstreamStatus: 200}
}

// evidenceRecords is one valid record of each record type of the schema, as its producer writes
// it, and what reads it.
func evidenceRecords() []struct {
	name string
	typ  reflect.Type
	json any
} {
	return []struct {
		name string
		typ  reflect.Type
		json any
	}{
		{"grant record", reflect.TypeFor[GrantEvidence](), fixtureGrantEvidence()},
		{"grant record of two repositories", reflect.TypeFor[GrantEvidence](), fixtureTwoRepositoryGrant()},
		{"call record", reflect.TypeFor[CallEvidence](), fixtureCallEvidence()},
		{"process line", reflect.TypeFor[ProcessEvidence](), ProcessEvidence{Version: 1, Incarnation: fixtureIncarnation, Seq: 0}},
		{"released value", reflect.TypeFor[ReleasedValue](), ReleasedValue{Name: "DATADOG_DISPATCH_RUM_READ", ValueVersion: "memory-2"}},
		{"horizon line", reflect.TypeFor[HorizonLine](), map[string]any{"generation": fixtureIncarnation, "created_at": "2026-12-07T10:00:00Z",
			"cursor": "x-00000000000000000042-0000000000000000007", "sealed": false, "complete_through": "2026-12-07T10:05:00.5Z"}},
		{"granted detail", reflect.TypeFor[GrantedEvidence](), map[string]any{"policy_revision": "42", "judge_evidence": fixtureGrantEvidence()}},
		{"judged detail", reflect.TypeFor[JudgedProvenance](), map[string]any{"applied": "unknown", "calls": []any{map[string]any{"key": "ACME_GITHUB_READ", "verdict": "granted"}}}},
		{"release detail", reflect.TypeFor[ReleaseEvidence](), map[string]any{"airlock": true, "incarnation": fixtureIncarnation,
			"values": []any{map[string]any{"name": "DATADOG_DISPATCH_RUM_READ", "value_version": "2"}}}},
		{"policy identity", reflect.TypeFor[headIdentity](), map[string]any{"identity_version": 1, "revision": "42", "snapshot_digest": fixtureDigest,
			"profile_generation": "3", "profile_file_digest": "", "configuration_digest": fixtureDigest, "descriptor_version": 1,
			"validated_revision": "42", "validated_at": "2026-12-07T10:00:00.123Z"}},
		{"classification", reflect.TypeFor[evidenceClasses](), fixtureClasses()},
	}
}

// fixtureClasses is a classification of one revision, one name with a row, a permission and a
// value version, and one source with a reserved operation.
func fixtureClasses() evidenceClasses {
	validated := "42"
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	revision := classifiedRevision(fixturePolicy())
	revision.ValidatedRevision, revision.ValidatedAt = &validated, &at
	return evidenceClasses{Version: 1, Revisions: []headIdentity{revision},
		Scopes: []classScope{{Name: "ACME_GITHUB_READ", Fingerprints: []string{fixtureHex},
			Allow:         []classRow{{Method: "GET", Host: "api.github.com", PathPrefix: "/repos/acme/app/", Class: ClassNone, Link: worldLink}},
			Permissions:   []classPermission{{Name: "contents:read", Class: ClassNone, Link: worldLink}},
			ValueVersions: []string{"2"}}},
		Sources: []classSource{{Name: "ACME_GITHUB", Reserved: []classReserved{
			{Method: "POST", Host: "api.github.com", Path: "/repos/acme/app/forks", Kind: "a", Link: worldLink}}}}}
}

// formSamples is, for each form of evidenceForms, the Go type of a field of it, values in it and
// values outside it, each as JSON writes it.
var formSamples = map[string]struct {
	typ     reflect.Type
	in, out []string
}{
	"version":            {intType, []string{`1`}, []string{`2`, `0`, `1.0`, `"1"`, `1e0`, `-1`, `null`}},
	"identity-version":   {intType, []string{`1`}, []string{`2`, `"1"`}},
	"decimal":            {stringType, []string{`"0"`, `"42"`, `"9223372036854775807"`}, []string{`"9223372036854775808"`, `"042"`, `"-1"`, `"+1"`, `42`, `""`, `"4 2"`}},
	"descriptor-version": {intType, []string{`1`, `2147483647`}, []string{`0`, `2147483648`, `"1"`, `1e0`}},
	"uuid":               {stringType, []string{`"` + fixtureGrant + `"`}, []string{`"00000000-0000-4000-8000-00000000000A"`, `"00000000000040008000000000000002"`, `"{` + fixtureGrant + `}"`, `""`}},
	"hex64":              {stringType, []string{`"` + fixtureHex + `"`}, []string{`""`, `"` + strings.ToUpper(fixtureHex) + `"`, `"` + fixtureDigest + `"`, `"` + fixtureHex[1:] + `"`}},
	"hex64-or-empty":     {stringType, []string{`""`, `"` + fixtureHex + `"`}, []string{`"` + fixtureHex + `0"`, `"x"`}},
	"sha256":             {stringType, []string{`"` + fixtureDigest + `"`}, []string{`"` + fixtureHex + `"`, `"SHA256:` + fixtureHex + `"`, `"sha256:"`, `""`}},
	"issue-key":          {stringType, []string{`"ACME-1"`, `"AB-12"`, `"ABCDEFGHIJ-9"`}, []string{`"acme-1"`, `"ACME-1 "`, `"A-1"`, `"ABCDEFGHIJK-1"`, `"ACME-"`, `"see ACME-1"`, `"ACME-12345678901234567890"`}},
	"model":              {stringType, []string{`"acme-model-1"`, `"us.acme.model-v1:0"`, `"модель"`}, []string{`""`, `"acme model"`, `"acme\nmodel"`, `"` + strings.Repeat("m", 201) + `"`}},
	"policy-name":        {stringType, []string{`"ACME_GITHUB_READ"`, `"A"`, `"github.legion"`, `"datadog.acme.read-only"`, `"` + strings.Repeat("A", 512) + `"`}, []string{`""`, `"acme_github"`, `"ACME__READ"`, `"ACME_"`, `"_ACME"`, `"1ACME"`, `"github"`, `"github.Legion"`, `"github.-x"`, `"github..x"`, `"x.y-"`, `"a.` + strings.Repeat("b", 199) + `"`}},
	"decided-by":         {stringType, []string{`"judge"`, `"person"`, `"automatic"`}, []string{`"Judge"`, `"model"`, `""`}},
	"delivery":           {stringType, []string{`"airlock"`, `"released"`}, []string{`"release"`, `""`}},
	"target-kind":        {stringType, []string{`"github-repository"`, `"azure-resource-group"`, `"google-project"`, `"tailscale-device"`}, []string{`"github"`, `""`}},
	"method":             {stringType, []string{`"GET"`, `"OPTIONS"`, `"OTHER"`}, []string{`"PROPFIND"`, `"get"`, `"CONNECT"`, `""`}},
	"outcome":            {stringType, []string{`"forwarded"`, `"unknown"`, `"refused"`, `"failed"`, `"answered"`}, []string{`"allowed"`, `""`}},
	"call-verdict":       {stringType, []string{`"granted"`, `"denied"`, `"person"`, `"failed"`}, []string{`"grant"`, `""`}},
	"confined-route":     {stringType, []string{`"api.github.com/repos/{}/{}"`, `"api.tailscale.com/api/v2/device/{}/routes"`}, []string{`"api.github.com/graphql"`, `"api.github.com/repos/acme/app"`, `""`}},
	"target-resource":    {stringType, []string{`"acme/app"`, `"00000000-0000-4000-8000-000000000002/rg-1"`, `"acme-project"`, `"node-1"`}, []string{`"Acme/app"`, `"acme/app/x"`, `""`, `"/rg-1"`}},
	"host":               {stringType, []string{`"api.github.com"`, `"localhost"`}, []string{`"API.github.com"`, `"api.github.com:443"`, `"10.0.0.1"`, `"*.github.com"`, `""`, `"-a.com"`}},
	"allow-method":       {stringType, []string{`"GET"`, `"VERSION-CONTROL"`, `"get"`, `"M-SEARCH"`, `"GET X"`, `"` + strings.Repeat("M", 300) + `"`}, []string{`""`, `"GET\n"`, `"GET\u007f"`, `1`}},
	"allow-host":         {stringType, []string{`"API.GitHub.com"`, `"api.github.com"`, `"*.github.com"`, `"a_b.api.github.com"`, `"` + strings.Repeat("a", 64) + `.example.com"`, `"` + strings.Repeat("a.", 140) + `com"`}, []string{`""`, `"api github.com"`, `"api.github.com\n"`, `1`}},
	"path-prefix":        {stringType, []string{`"/"`, `"/repos/acme/app/"`, `"/a~b(c)%41"`, `""`, `"/a b"`, `"/a\u00e9"`, `"/` + strings.Repeat("a", 300) + `"`}, []string{`1`, `null`, `true`}},
	"code":               {stringType, []string{`"TARGET_MISMATCH"`, `"HTTP_502"`}, []string{`"target_mismatch"`, `"_X"`, `""`, `"TARGET-MISMATCH"`}},
	"status":             {intType, []string{`100`, `200`, `599`}, []string{`99`, `600`, `"200"`, `200.0`}},
	"call-seq":           {intType, []string{`1`, `9007199254740993`}, []string{`0`, `-1`, `1.5`, `"1"`}},
	"last-seq":           {intType, []string{`0`, `12`}, []string{`-1`, `-0`, `0.0`, `"0"`}},
	"value-version":      {stringType, []string{`"1"`, `"memory-2"`, `"a1b2c3d4-0000-4000-8000-000000000001"`}, []string{`""`, `"-1"`, `"v 1"`, `"v/1"`, `"` + strings.Repeat("1", 65) + `"`}},
	"class":              {stringType, []string{`"none"`, `"a"`, `"d"`}, []string{`"e"`, `"None"`, `""`, `"high"`}},
	"reserved-kind":      {stringType, []string{`"a"`, `"b"`, `"c"`, `"d"`}, []string{`"none"`, `"e"`, `""`}},
	"link":               {stringType, []string{`"` + worldLink + `"`, `"dispatch://ACME-1/spec#b-r1"`}, []string{`"see review"`, `""`, `"https://x/` + strings.Repeat("a", 1024) + `"`, `"https://x/\u00e9"`}},
	"permission":         {stringType, []string{`"contents:read"`, `"pull_requests=write"`}, []string{`"contents read"`, `""`, `"` + strings.Repeat("p", 201) + `"`}},
	"bool":               {boolType, []string{`true`, `false`}, []string{`"true"`, `0`, `null`}},
	"applied":            {appliedType, []string{`false`, `true`, `"unknown"`}, []string{`null`, `"true"`, `"Unknown"`, `1`}},
	"utc-time":           {timeType, []string{`"2026-12-07T10:00:00Z"`, `"2026-12-07T10:00:00.5Z"`}, []string{`"2026-12-07T10:00:00.50Z"`, `"2026-12-07T10:00:00+00:00"`, `"2026-12-07 10:00:00Z"`, `""`}},
	"entry-time":         {timeType, []string{`"2026-12-07T18:08:40.895651096Z"`, `"2026-12-07T18:08:40.100Z"`}, []string{`"2026-12-07T18:08:40+01:00"`, `"2026-12-07"`, `1`}},
	"cursor":             {cursorType, []string{`"x-00000000000000000042-0000000000000000007"`, `"l-00000000000000000000-0000000000000000001"`}, []string{`"x-42-7"`, `"l-00000000000000000001-0000000000000000001"`, `""`}},
	"uuid-or-empty":      {stringType, []string{`""`, `"` + fixtureGrant + `"`}, []string{`"grant"`, `null`}},
	"airlock-caller":     {stringType, []string{`""`, `"` + fixtureGrant + `"`, `"` + fixtureGrant + `@` + fixtureRequest + `"`}, []string{`"@` + fixtureRequest + `"`, `"` + fixtureGrant + `@"`, `"agent"`}},
	"identity":           {stringType, []string{`"{\"revision\":\"1\"}"`}, []string{`"` + strings.Repeat("x", maxIdentityBytes+1) + `"`, `1`}},
	"line-word":          {stringType, []string{`"` + AirlockCallMessage + `"`, `"another message"`, `"` + strings.Repeat("m", 300) + `"`}, []string{`1`, `null`}},
}

var (
	intType    = reflect.TypeFor[int64]()
	stringType = reflect.TypeFor[string]()
	boolType   = reflect.TypeFor[bool]()
)

// decodeSample reads {"v":raw} with one field of form, as the evidence readers read a member.
func decodeSample(form string, typ reflect.Type, raw string) (reflect.Value, *EvidenceFormError) {
	structType := reflect.StructOf([]reflect.StructField{{Name: "V", Type: typ, Tag: reflect.StructTag(`json:"v" form:"` + form + `"`)}})
	dst := reflect.New(structType)
	err := decodeEvidenceObject([]byte(`{"v":`+raw+`}`), compileEvidence(structType), dst.Interface(), "sample", "")
	return dst.Elem().Field(0), err
}

// recordFields is each field of a record type and of each record type inside it, as a path from
// the type, with its form tag and whether it holds one.
func recordFields(typ reflect.Type, at string, visit func(path string, field reflect.StructField)) {
	for i := range typ.NumField() {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		path := strings.TrimPrefix(at+"."+name, ".")
		visit(path, field)
		if _, scalar := field.Tag.Lookup("form"); scalar {
			continue
		}
		inner := field.Type
		if inner.Kind() == reflect.Pointer || inner.Kind() == reflect.Slice {
			inner = inner.Elem()
		}
		if inner.Kind() == reflect.Struct {
			recordFields(inner, path, visit)
		}
	}
}

// TestEveryEvidenceFieldHasAForm walks the members of every evidence record, the grant record and
// the call record among them, and of every record the readers read of a row's detail and a log
// line, and fails on one with no form: each field is a record of its own or names a form of
// evidenceForms. Each form takes a value in it and refuses values outside it through the reader
// itself, and every form has such a row. Then each record's producer form reads back whole, and
// each of its scalar members, set outside its form, is refused at that member's path: no field of
// any record passes unchecked.
func TestEveryEvidenceFieldHasAForm(t *testing.T) {
	t.Parallel()
	named := map[string]bool{}
	for _, record := range evidenceRecords() {
		recordFields(record.typ, "", func(path string, field reflect.StructField) {
			form, scalar := field.Tag.Lookup("form")
			inner := field.Type
			if inner.Kind() == reflect.Pointer || inner.Kind() == reflect.Slice {
				inner = inner.Elem()
			}
			switch _, known := evidenceForms[form]; {
			case scalar && !known:
				t.Errorf("%s: %s names the form %q, which evidenceForms does not hold", record.name, path, form)
			case scalar:
				named[form] = true
			case inner.Kind() != reflect.Struct:
				t.Errorf("%s: %s (%s) has no form", record.name, path, field.Type)
			}
		})
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[entryHead](), reflect.TypeFor[callEntry](), reflect.TypeFor[refusalEntry](),
		reflect.TypeFor[processEntry](), reflect.TypeFor[revisionEntry](), reflect.TypeFor[horizonEntry]()} {
		recordFields(typ, "", func(_ string, field reflect.StructField) {
			if form, scalar := field.Tag.Lookup("form"); scalar {
				named[form] = true
			}
		})
	}
	for form := range evidenceForms {
		if !named[form] {
			t.Errorf("the form %q is no field's", form)
		}
		if _, held := formSamples[form]; !held {
			t.Errorf("the form %q has no row of formSamples", form)
		}
		if bound := (&evidenceNode{form: evidenceForms[form]}).rawBound(); bound > maxEvidenceToken {
			t.Errorf("the form %q keeps up to %d bytes, more than the capture's buffer of %d", form, bound, maxEvidenceToken)
		}
	}
	for form, samples := range formSamples {
		if _, known := evidenceForms[form]; !known {
			t.Errorf("formSamples holds %q, which is no form", form)
			continue
		}
		for _, raw := range samples.in {
			if _, err := decodeSample(form, samples.typ, raw); err != nil {
				t.Errorf("form %s refused %s, which is in it: %v", form, raw, err)
			}
		}
		for _, raw := range samples.out {
			if _, err := decodeSample(form, samples.typ, raw); err == nil || err.Path != "v" {
				t.Errorf("form %s took %s, which is outside it: %v", form, raw, err)
			}
		}
	}

	for _, record := range evidenceRecords() {
		valid, err := json.Marshal(record.json)
		if err != nil {
			t.Fatal(err)
		}
		schema := compileEvidence(record.typ)
		dst := reflect.New(record.typ)
		if err := decodeEvidenceObject(valid, schema, dst.Interface(), record.name, ""); err != nil {
			t.Fatalf("%s: the producer's record is refused: %v", record.name, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(valid, &doc); err != nil {
			t.Fatal(err)
		}
		mutated := 0
		recordFields(record.typ, "", func(path string, field reflect.StructField) {
			form, scalar := field.Tag.Lookup("form")
			if !scalar || form == "line-word" {
				return
			}
			outside := formSamples[form].out[0]
			if field.Type.Kind() == reflect.Slice {
				outside = "[" + outside + "]"
			}
			changed, ok := setAtPath(doc, path, json.RawMessage(outside))
			if !ok {
				return
			}
			mutated++
			raw, _ := json.Marshal(changed)
			err := decodeEvidenceObject(raw, schema, reflect.New(record.typ).Interface(), record.name, "")
			if err == nil || stripIndexes(err.Path) != path || err.Code != "form" {
				t.Errorf("%s: %s set to %s outside its form %s was read: %v", record.name, path, outside, form, err)
			}
		})
		if mutated == 0 {
			t.Errorf("%s: no member was set outside its form", record.name)
		}
	}
}

// setAtPath is a copy of doc with the member at path, its first element where it crosses a list,
// set to value; false where doc holds no such member.
func setAtPath(doc map[string]any, path string, value json.RawMessage) (map[string]any, bool) {
	var copied map[string]any
	raw, _ := json.Marshal(doc)
	_ = json.Unmarshal(raw, &copied)
	var node any = copied
	parts := strings.Split(path, ".")
	for i, part := range parts {
		object, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		if i == len(parts)-1 {
			if _, held := object[part]; !held {
				return nil, false
			}
			object[part] = value
			return copied, true
		}
		node = object[part]
		if list, isList := node.([]any); isList {
			if len(list) == 0 {
				return nil, false
			}
			node = list[0]
		}
	}
	return nil, false
}

func stripIndexes(path string) string {
	for {
		open := strings.IndexByte(path, '[')
		if open < 0 {
			return path
		}
		close := strings.IndexByte(path[open:], ']')
		path = path[:open] + path[open+close+1:]
	}
}

// grantedRow is a projected request.granted row whose detail holds evidence, as the archive holds
// one: the real v1 projection of the detail, over the span source the tests share.
func grantedRow(t *testing.T, evidence any) []byte {
	t.Helper()
	detail, err := json.Marshal(map[string]any{"detail": "", "policy_revision": "42", "record_id": fixtureHex, "scope_digest": fixtureHex, "judge_evidence": evidence})
	if err != nil {
		t.Fatal(err)
	}
	return evidenceRow(t, KindRequestGranted, fixtureGrant, detail, json.RawMessage(`{"session":"s-1"}`), 4096)
}

// grantRecordDoc is the fixture grant record as a generic object, for a row to change.
func grantRecordDoc(t *testing.T) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(fixtureGrantEvidence())
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// callLineEntries is a --calls file of one airlock call line, in the captured envelope, whose
// judge_evidence member is evidence.
func callLineEntries(t *testing.T, evidence any) []byte {
	t.Helper()
	return entriesOf(t, map[string]any{"message": AirlockCallMessage, "grant": fixtureGrant, "method": "GET", "path": "/repos/acme/app",
		"status": 200, "judge_evidence": evidence})
}

func callRecordDoc(t *testing.T) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(fixtureCallEvidence())
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// readEntries is every entry of a --calls file, or its error.
func readEntries(input []byte) ([]EvidenceEntry, error) {
	var entries []EvidenceEntry
	err := ReadEvidenceEntries(bytes.NewReader(input), func(e EvidenceEntry) error {
		entries = append(entries, e)
		return nil
	})
	return entries, err
}

// wantRefused fails t unless report exits 3 refusing form's record, path and code, and holds none
// of planted.
func wantRefused(t *testing.T, report EvidenceReport, form *EvidenceFormError, planted []string) {
	t.Helper()
	wantExit(t, report, 3)
	if r := report.Refusal; r == nil || r.Record != form.Record || r.Path != form.Path || r.Code != form.Code {
		t.Errorf("refusal %+v; want %+v", report.Refusal, form)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range planted {
		if bytes.Contains(encoded, []byte(value)) {
			t.Errorf("the report holds %q: %s", value, encoded)
		}
	}
}

// TestTheProjectorRefusesAnUnsafeRecord holds the schema's rows at the readers the projector reads
// through: an archived row's grant record (InspectProjectionEvidence) and a log line's call record
// (ReadEvidenceEntries) are each refused for an unknown member, an issue key outside its form, a
// resolved_resource that holds a GitHub token's shape, a method outside its list, a member named
// twice or in another case, and a fixed field that holds a credential's shape, which the archive's
// own redaction marks: each is an *EvidenceFormError naming the record and the member, and holding
// none of the values. The archive verifier's scan of each row still passes, since a field's form
// is no fault of the row's JSON: the projector, reading the row's evidence once the row verified,
// is what refuses it, and its report of each exits 3 and names the record, the path and the code
// and none of the values.
func TestTheProjectorRefusesAnUnsafeRecord(t *testing.T) {
	t.Parallel()
	token := shaped("ghp", "_", strings.Repeat("notasecretgh", 3))
	awsShaped := shaped("AK", "IA", "NOTASECRETAWS000")
	set := func(doc map[string]any, path string, value any) map[string]any {
		raw, _ := json.Marshal(value)
		changed, ok := setAtPath(doc, path, raw)
		if !ok {
			t.Fatalf("the fixture holds no %s", path)
		}
		return changed
	}
	with := func(doc map[string]any, key string, value any) map[string]any {
		raw, _ := json.Marshal(doc)
		var copied map[string]any
		_ = json.Unmarshal(raw, &copied)
		copied[key] = value
		return copied
	}
	renamed := func(doc map[string]any, from, to string) map[string]any {
		copied := with(doc, to, doc[from])
		delete(copied, from)
		return copied
	}
	without := func(doc map[string]any, key string) map[string]any {
		copied := with(doc, key, nil)
		delete(copied, key)
		return copied
	}

	t.Run("an archived grant record", func(t *testing.T) {
		doc := grantRecordDoc(t)
		for _, row := range []struct {
			name, path, code string
			row              []byte
			planted          []string
		}{
			{"an unknown member", "detail.judge_evidence", "unknown member", grantedRow(t, with(doc, "reason_text", "x")), nil},
			{"an issue key outside its form", "detail.judge_evidence.issue_key", "form", grantedRow(t, set(doc, "issue_key", "acme-1")), []string{"acme-1"}},
			{"a target resource that holds a token's shape, which the archive marks", "detail.judge_evidence.names[0].target_resources[0]", "form",
				grantedRow(t, set(doc, "names.target_resources", []string{token + "/app"})), []string{token}},
			{"a name that holds an AWS key's shape", "detail.judge_evidence.names[0].name", "form", grantedRow(t, set(doc, "names.name", awsShaped)), []string{awsShaped}},
			{"a member in another case", "detail.judge_evidence.issue_key", "member in another case", grantedRow(t, renamed(doc, "issue_key", "Issue_Key")), nil},
			{"a missing member", "detail.judge_evidence.scope_digest", "missing member", grantedRow(t, without(doc, "scope_digest")), nil},
			{"a member named twice", "detail.judge_evidence.version", "duplicate member",
				bytes.Replace(grantedRow(t, doc), []byte(`"judge_evidence":{`), []byte(`"judge_evidence":{"version":1,`), 1), nil},
			{"a credential's shape the archive did not mark", "detail.judge_evidence.names[0].target_resources[0]", "redacted",
				bytes.Replace(grantedRow(t, doc), []byte(`"acme/app"`), []byte(`"`+token+`"`), 1), []string{token}},
			{"a target field of a name with no target kind", "detail.judge_evidence.names[1]", "target field with no target kind",
				grantedRow(t, set(doc, "names", []any{doc["names"].([]any)[0], map[string]any{"name": "B", "decided_by": "person", "delivery": "released", "fingerprint": "", "target_resources": []string{"acme/app"}}})), nil},
			{"an empty list of target resources", "detail.judge_evidence.names[0].target_resources", "form",
				grantedRow(t, set(doc, "names.target_resources", []string{})), nil},
			{"an empty list of target resources of a name with no target kind", "detail.judge_evidence.names[1].target_resources", "form",
				grantedRow(t, set(doc, "names", []any{doc["names"].([]any)[0], map[string]any{"name": "B", "decided_by": "person", "delivery": "released", "fingerprint": "", "target_resources": []string{}}})), nil},
			{"target resources out of order", "detail.judge_evidence.names[0].target_resources", "form",
				grantedRow(t, set(doc, "names.target_resources", []string{"acme/lib", "acme/app"})), nil},
			{"a target resource named twice", "detail.judge_evidence.names[0].target_resources", "form",
				grantedRow(t, set(doc, "names.target_resources", []string{"acme/app", "acme/app"})), nil},
			{"more target resources than a target's locations hold", "detail.judge_evidence.names[0].target_resources", "form",
				grantedRow(t, set(doc, "names.target_resources", manyRepositories(record.MaxTargetLocations+1))), nil},
			{"a target resource of another kind", "detail.judge_evidence.names[0]", "target resource outside its kind",
				grantedRow(t, set(doc, "names.target_resources", []string{"acme-project"})), nil},
			{"a target resource that is no string", "detail.judge_evidence.names[0].target_resources[0]", "form",
				grantedRow(t, set(doc, "names.target_resources", []any{nil})), nil},
			{"target resources that are no list", "detail.judge_evidence.names[0].target_resources", "type",
				grantedRow(t, set(doc, "names.target_resources", "acme/app")), nil},
			{"a target kind with no target resource", "detail.judge_evidence.names[0]", "target kind with no target resource",
				grantedRow(t, set(doc, "names", []any{map[string]any{"name": "B", "decided_by": "judge", "delivery": "airlock", "fingerprint": "", "target_kind": "github-repository"}})), nil},
		} {
			t.Run(row.name, func(t *testing.T) {
				root, evidence, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(row.row))
				if err != nil || root.AuditID != fixtureIdentity().AuditID {
					t.Fatalf("the verifier's scan failed the row's JSON: %v", err)
				}
				var form *EvidenceFormError
				if !errors.As(evidence.Err(), &form) || form.Record != string(KindRequestGranted) || form.Path != row.path || form.Code != row.code {
					t.Fatalf("Err = %v, want %s at %s", evidence.Err(), row.code, row.path)
				}
				if evidence.Granted != nil {
					t.Error("a row with a member outside its form still holds its evidence")
				}
				for _, planted := range append(row.planted, "reason_text") {
					if strings.Contains(form.Error(), planted) {
						t.Errorf("the refusal %q names a value", form.Error())
					}
				}
				if _, err := InspectProjectionJSON(ProjectionVersion1, bytes.NewReader(row.row)); err != nil {
					t.Errorf("the scan with no capture refused the row: %v", err)
				}
				// The archive reader hands the row's refusal to the projector with its index.
				w := newWorld(t)
				w.genOf(worldGeneration).refused[2] = form
				wantRefused(t, w.project(), form, append(row.planted, "reason_text"))
			})
		}
	})

	t.Run("a logged call record", func(t *testing.T) {
		doc := callRecordDoc(t)
		for _, row := range []struct {
			name, path, code string
			entries          []byte
			planted          []string
		}{
			{"an unknown member", "jsonPayload.judge_evidence", "unknown member", callLineEntries(t, with(doc, "request_path", "/x")), nil},
			{"a resolved resource that holds a GitHub token's shape", "jsonPayload.judge_evidence.resolved_resource", "redacted",
				callLineEntries(t, set(doc, "resolved_resource", token)), []string{token}},
			{"a method outside its list", "jsonPayload.judge_evidence.method", "form", callLineEntries(t, set(doc, "method", "PROPFIND")), []string{"PROPFIND"}},
			{"a member in another case", "jsonPayload.judge_evidence.grant_id", "member in another case", callLineEntries(t, renamed(doc, "grant_id", "Grant_ID")), nil},
			{"a member named twice", "jsonPayload.judge_evidence.seq", "duplicate member",
				bytes.Replace(callLineEntries(t, doc), []byte(`"seq": 7`), []byte(`"seq": 7, "seq": 8`), 1), nil},
			{"a confined route of another kind", "jsonPayload.judge_evidence", "confined route outside its kind",
				callLineEntries(t, set(doc, "confined_route", "api.tailscale.com/api/v2/device/{}")), nil},
			{"a seq of 0", "jsonPayload.judge_evidence.seq", "form", callLineEntries(t, set(doc, "seq", 0)), nil},
			{"target resources out of order", "jsonPayload.judge_evidence.target_resources", "form",
				callLineEntries(t, set(doc, "target_resources", []string{"acme/lib", "acme/app"})), nil},
			{"a target resource of another kind", "jsonPayload.judge_evidence", "target resource outside its kind",
				callLineEntries(t, set(doc, "target_resources", []string{"acme/app", "node-1"})), nil},
			// An uppercase name's form takes an AWS key id's shape: only the shared redactor refuses it.
			{"a name that holds an AWS key's shape", "jsonPayload.judge_evidence.name", "redacted", callLineEntries(t, set(doc, "name", awsShaped)), []string{awsShaped}},
			{"an allow prefix longer than a log line's field that holds a GitHub token's shape", "jsonPayload.judge_evidence.allow.pathPrefix", "redacted",
				callLineEntries(t, set(doc, "allow.pathPrefix", "/repos/acme/app/"+strings.Repeat("a", 300)+"/"+token)), []string{token}},
		} {
			t.Run(row.name, func(t *testing.T) {
				entries, err := readEntries(row.entries)
				var form *EvidenceFormError
				if !errors.As(err, &form) || form.Record != "log entry 0" || form.Path != row.path || form.Code != row.code {
					t.Fatalf("read %d entries, %v; want %s at %s", len(entries), err, row.code, row.path)
				}
				for _, planted := range append(row.planted, "request_path") {
					if strings.Contains(form.Error(), planted) {
						t.Errorf("the refusal %q names a value", form.Error())
					}
				}
				w := newWorld(t)
				report, err := ProjectEvidence(EvidenceInput{Archive: w.archive(), Calls: bytes.NewReader(row.entries), Classes: w.classesFile(),
					From: w.from, To: w.to, Lookback: w.lookback, Padding: w.padding})
				if err != nil {
					t.Fatal(err)
				}
				wantRefused(t, report, form, append(row.planted, "request_path"))
			})
		}
	})
}

// sentinel is text no evidence form holds: a caller's own words, planted in every place a caller,
// a person or a model writes, and in every value the readers read past.
const sentinel = "zq sentinel qz"

// TestTheReportHoldsNoSentinel plants a sentinel in the reason, the path, the query, a header, the
// body and the value of each input record and log entry the projector reads, beside evidence in
// its form, and finds it in no byte of what the readers hand the projector, nor of their errors:
// the archived rows' evidence (InspectProjectionEvidence) and the log entries' (ReadEvidenceEntries),
// each read whole and in pieces. Then the projector reads those rows and entries, and the refused
// row and entry, and the sentinel is in no byte of its reports.
func TestTheReportHoldsNoSentinel(t *testing.T) {
	t.Parallel()
	caller := map[string]any{"reason": sentinel, "path": "/repos/acme/app?q=" + sentinel, "query": "q=" + sentinel,
		"header": "Authorization: Bearer " + sentinel, "body": `{"target":"` + sentinel + `"}`, "value": sentinel}
	merge := func(object map[string]any) map[string]any {
		for key, value := range caller {
			object[key] = value
		}
		return object
	}
	facts := json.RawMessage(`{"reason":"` + sentinel + `","detail":"` + sentinel + `","session":"s-1"}`)
	detail := func(object map[string]any) json.RawMessage {
		raw, err := json.Marshal(merge(object))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	rows := [][]byte{
		evidenceRow(t, KindRequestGranted, fixtureGrant, detail(map[string]any{"detail": sentinel, "policy_revision": "42", "judge_evidence": fixtureGrantEvidence()}), facts, 7),
		evidenceRow(t, KindRequestJudged, fixtureGrant, detail(map[string]any{"applied": true, "raw_answer": sentinel, "error": sentinel,
			"calls": []any{merge(map[string]any{"key": "ACME_GITHUB_READ", "verdict": "granted", "raw_answer": sentinel})}}), facts, 7),
		evidenceRow(t, KindGrantUsed, fixtureGrant, detail(map[string]any{"airlock": true, "incarnation": fixtureIncarnation, "call_reason": sentinel,
			"command": []string{"curl", "-H", "Authorization: " + sentinel, "https://api.github.com/x?q=" + sentinel, "-d", sentinel},
			"values":  []any{map[string]any{"name": "ACME_GITHUB_READ", "value_version": "2"}}}), facts, 7),
		evidenceRow(t, KindRequestDenied, "", detail(map[string]any{"detail": sentinel}), facts, 7),
	}
	var read bytes.Buffer
	archived := ArchiveIndex{}
	for _, row := range rows {
		for _, size := range []int{len(row), 3} {
			root, evidence, err := InspectProjectionEvidence(ProjectionVersion1, shortJSONReader{bytes.NewReader(row), size})
			if err != nil || evidence.Err() != nil {
				t.Fatalf("a row with caller text beside its evidence was refused: %v, %v", err, evidence.Err())
			}
			if size == len(row) && evidence.Kind != "" {
				archived.Start, archived.End = GenerationStart(root.SourceGeneration), root.Cursor()
				archived.Rows = append(archived.Rows, ArchiveRow{Cursor: root.Cursor(), At: worldFrom, Evidence: evidence})
			}
			report, _ := json.Marshal(evidence)
			read.Write(report)
		}
	}
	// A row whose kept member is outside its form: neither its evidence nor its error holds
	// what the caller wrote beside it.
	bad := grantRecordDoc(t)
	bad["issue_key"] = "not a key"
	_, refused, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(evidenceRow(t, KindRequestGranted, fixtureGrant,
		detail(map[string]any{"judge_evidence": bad}), facts, 7)))
	if err != nil || refused.Err() == nil {
		t.Fatalf("the refused row read as %v, %v", err, refused.Err())
	}
	report, _ := json.Marshal(refused)
	read.Write(report)
	read.WriteString(refused.Err().Error())

	entries := entriesOf(t,
		merge(map[string]any{"message": AirlockCallMessage, "grant": fixtureGrant, "method": "GET", "judge_evidence": fixtureCallEvidence()}),
		merge(map[string]any{"message": AirlockRefusalMessage, "caller_class": AirlockCallerClass, "caller": fixtureGrant + "@" + fixtureRequest,
			"code": "NOT_ALLOWED", "judge_evidence": fixtureCallEvidence()}),
		merge(map[string]any{"message": EvidenceMarkMessage, "judge_evidence": ProcessEvidence{Version: 1, Incarnation: fixtureIncarnation, Seq: 3}}),
		merge(map[string]any{"message": HorizonMessage, "generation": fixtureIncarnation, "created_at": "2026-12-07T10:00:00Z",
			"cursor": "x-00000000000000000042-0000000000000000007", "sealed": false, "complete_through": "2026-12-07T10:05:00Z"}),
		merge(map[string]any{"message": "broker: edge request " + sentinel}),
		merge(map[string]any{"message": AirlockRefusalMessage, "caller_class": "api", "caller": sentinel}),
	)
	got, err := readEntries(entries)
	if err != nil || len(got) != 6 {
		t.Fatalf("read %d entries: %v", len(got), err)
	}
	report, _ = json.Marshal(got)
	read.Write(report)
	for _, form := range []string{"jsonPayload.judge_evidence.host"} {
		changed := callRecordDoc(t)
		changed["host"] = sentinel
		_, err := readEntries(entriesOf(t, merge(map[string]any{"message": AirlockCallMessage, "judge_evidence": changed})))
		if err == nil || !strings.Contains(err.Error(), form) {
			t.Fatalf("a host of caller text was read: %v", err)
		}
		read.WriteString(err.Error())
	}
	// The projector's reports on the same inputs: the rows and entries read whole, the refused row
	// and the refused entry.
	classes := newWorld(t).classesFile()
	project := func(archive EvidenceArchive, calls []byte) []byte {
		report, err := ProjectEvidence(EvidenceInput{Archive: archive, Calls: bytes.NewReader(calls), Classes: classes,
			From: time.Date(2026, 12, 7, 17, 59, 0, 0, time.UTC), To: time.Date(2026, 12, 7, 18, 10, 0, 0, time.UTC),
			Lookback: time.Hour, Padding: DefaultEvidencePadding})
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(report)
		return encoded
	}
	projected := project(EvidenceArchive{Indexes: []ArchiveIndex{archived}}, entries)
	var form *EvidenceFormError
	errors.As(refused.Err(), &form)
	refusedRow := project(EvidenceArchive{Indexes: []ArchiveIndex{{Start: archived.Start, Refused: form}}}, entries)
	changed := callRecordDoc(t)
	changed["host"] = sentinel
	refusedEntry := project(EvidenceArchive{Indexes: []ArchiveIndex{archived}},
		entriesOf(t, merge(map[string]any{"message": AirlockCallMessage, "judge_evidence": changed})))
	for _, report := range [][]byte{read.Bytes(), projected, refusedRow, refusedEntry} {
		if bytes.Contains(report, []byte("sentinel")) {
			t.Fatalf("what the readers hand the projector, or its report, holds the sentinel: %s", report)
		}
	}
	if !bytes.Contains(read.Bytes(), []byte(fixtureIncarnation)) || !bytes.Contains(read.Bytes(), []byte("ACME-1")) ||
		!bytes.Contains(projected, []byte(`"grant_id":"`+fixtureGrant+`"`)) || !bytes.Contains(projected, []byte(`"issue_key":"ACME-1"`)) ||
		!bytes.Contains(projected, []byte(`"name":"ACME_GITHUB_READ"`)) || !bytes.Contains(refusedRow, []byte(`"exit":3`)) ||
		!bytes.Contains(refusedEntry, []byte(`"exit":3`)) {
		t.Fatalf("the readers or the projector handed no evidence at all, so the sentinel's absence shows nothing: %s", projected)
	}
}

// entriesOf is a --calls file of entries in the captured envelope (testdata/calls.json's first
// entry), each with payload as its jsonPayload, written as gcloud writes them.
func entriesOf(t *testing.T, payloads ...map[string]any) []byte {
	t.Helper()
	captured, err := capturedEntries()
	if err != nil {
		t.Fatal(err)
	}
	entries := make([]any, 0, len(payloads))
	for i, payload := range payloads {
		var entry map[string]any
		if err := json.Unmarshal(captured[0], &entry); err != nil {
			t.Fatal(err)
		}
		entry["insertId"] = fmt.Sprintf("%016d", i+1)
		entry["timestamp"] = time.Date(2026, 12, 7, 18, 0, i, 0, time.UTC).Format(time.RFC3339Nano)
		entry["jsonPayload"] = payload
		entries = append(entries, entry)
	}
	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestEachReaderKeepsTheEvidenceAndNothingElse reads each record of the schema as a producer
// writes it, through the reader of its surface, and gets back the record whole: what the
// producers' tests write is what the projector reads. A grant whose GitHub target names two
// repositories, written through TargetResourcesOf from the target's resources in any case and
// order, reads back as their canonical list, which Holds each of and nothing else.
func TestEachReaderKeepsTheEvidenceAndNothingElse(t *testing.T) {
	t.Parallel()
	_, granted, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(grantedRow(t, fixtureGrantEvidence())))
	want := fixtureGrantEvidence()
	if err != nil || granted.Err() != nil || granted.Kind != KindRequestGranted || granted.RequestID != fixtureRequest || granted.GrantID != fixtureGrant ||
		granted.Granted == nil || granted.Granted.PolicyRevision != "42" || !reflect.DeepEqual(granted.Granted.Evidence, &want) {
		t.Fatalf("the grant record read back as %+v (%v, %v)", granted.Granted, err, granted.Err())
	}
	two := fixtureGrantEvidence()
	two.Names[0].TargetResources = TargetResourcesOf([]string{"acme/Lib", "acme/app", "acme/lib"})
	_, twoRead, err := InspectProjectionEvidence(ProjectionVersion1, bytes.NewReader(grantedRow(t, two)))
	if err != nil || twoRead.Err() != nil || twoRead.Granted == nil || !reflect.DeepEqual(twoRead.Granted.Evidence, &two) {
		t.Fatalf("the grant record of two repositories read back as %+v (%v, %v)", twoRead.Granted, err, twoRead.Err())
	}
	// A served uppercase name has no bound of the policy's own (policy's namePattern); a store of
	// 512-byte names (secretstore/aws, secretstore/memory) serves one, and the streamed capture
	// keeps that one field whole, in every piece size.
	long := fixtureGrantEvidence()
	long.Names[0].Name = strings.Repeat("A", 512)
	for _, size := range []int{4096, 3} {
		_, longRead, err := InspectProjectionEvidence(ProjectionVersion1, shortJSONReader{bytes.NewReader(grantedRow(t, long)), size})
		if err != nil || longRead.Err() != nil || longRead.Granted == nil || !reflect.DeepEqual(longRead.Granted.Evidence, &long) {
			t.Fatalf("the grant record of a 512-byte name read back in pieces of %d as %+v (%v, %v)", size, longRead.Granted, err, longRead.Err())
		}
	}
	resources := twoRead.Granted.Evidence.Names[0].TargetResources
	if !slices.Equal(resources, TargetResources{"acme/app", "acme/lib"}) {
		t.Errorf("target_resources = %q; want acme/app and acme/lib once each", resources)
	}
	for resource, held := range map[string]bool{"acme/app": true, "acme/lib": true, "acme/other": false, "acme/App": false, "acme": false, "": false} {
		if resources.Holds(resource) != held {
			t.Errorf("Holds(%q) = %t; want %t", resource, !held, held)
		}
	}
	if TargetResourcesOf(nil) != nil {
		t.Error("a target of no resource writes target_resources, which a name with no target kind does not hold")
	}
	process := ProcessEvidence{Version: 1, Incarnation: fixtureIncarnation, Seq: 0}
	entries, err := readEntries(entriesOf(t,
		map[string]any{"message": AirlockCallMessage, "grant": fixtureGrant, "judge_evidence": fixtureCallEvidence()},
		map[string]any{"message": AirlockCallMessage, "grant": fixtureGrant},
		map[string]any{"message": EvidenceStartMessage, "judge_evidence": process},
		map[string]any{"message": PolicyRevisionMessage, "identity": `{"configuration_digest":"` + fixtureDigest + `","descriptor_version":1,"identity_version":1,` +
			`"profile_file_digest":"` + fixtureHex + `","profile_generation":"3","revision":"42","snapshot_digest":"` + fixtureDigest + `","validated_at":null,"validated_revision":null}`},
	))
	call := fixtureCallEvidence()
	policy := fixturePolicy()
	if err != nil || len(entries) != 4 ||
		entries[0].Line != LineCall || entries[0].Grant != fixtureGrant || !reflect.DeepEqual(entries[0].Call, &call) ||
		entries[1].Line != LineCall || entries[1].Call != nil ||
		entries[2].Line != LineStart || !reflect.DeepEqual(entries[2].Process, &process) ||
		entries[3].Line != LinePolicyRevision || !reflect.DeepEqual(entries[3].Revision, &policy) {
		t.Fatalf("the log entries read back as %+v (%v)", entries, err)
	}
	if !entries[0].Time.Equal(time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("the entry's time is %s, not its timestamp", entries[0].Time)
	}
	for i, e := range entries {
		if e.Index != i {
			t.Errorf("entry %d reads as index %d", i, e.Index)
		}
	}
}

// manyRepositories is n repositories of one account as target_resources entries, sorted and each
// once.
func manyRepositories(n int) []string {
	repositories := make([]string, n)
	for i := range repositories {
		repositories[i] = fmt.Sprintf("acme/r%04d", i)
	}
	return repositories
}

// TestAConfinedRouteIsProxyrulesOwn: the kinds a record's target_kind takes are record's, which
// proxyrules spells alike, and a call record's confined_route is held to each kind's routes as
// proxyrules spells them, every one of them and no route of another kind.
func TestAConfinedRouteIsProxyrulesOwn(t *testing.T) {
	t.Parallel()
	if !slices.Equal(record.TargetKinds, proxyrules.TargetKinds) {
		t.Fatalf("record's target kinds %q are not proxyrules' %q", record.TargetKinds, proxyrules.TargetKinds)
	}
	for i, kind := range record.TargetKinds {
		routes := proxyrules.ConfinedRouteSpellings(kind)
		if len(routes) == 0 {
			t.Errorf("%s has no confined route", kind)
		}
		other := record.TargetKinds[(i+1)%len(record.TargetKinds)]
		for _, route := range routes {
			if !ValidConfinedRoute(kind, route) || ValidConfinedRoute(other, route) {
				t.Errorf("%s's route %q is not read as %s's alone", kind, route, kind)
			}
			if _, err := decodeSample("confined-route", stringType, `"`+route+`"`); err != nil {
				t.Errorf("the form confined-route refuses %s's route %q: %v", kind, route, err)
			}
		}
	}
}

// inWindow is the time minutes after the world's window opens.
func inWindow(minutes int) time.Time { return worldFrom.Add(time.Duration(minutes) * time.Minute) }

// callOutcome sets c's outcome and the status, upstream status and code that go with it.
func callOutcome(c *CallEvidence, outcome CallOutcome) {
	c.Outcome, c.Code, c.Status, c.UpstreamStatus = outcome, "", 200, 200
	switch outcome {
	case OutcomeUnknown, OutcomeFailed:
		c.Status, c.UpstreamStatus = 502, 0
	case OutcomeRefused:
		c.Code, c.Status, c.UpstreamStatus = "ROUTE_NOT_CONFINED", 403, 0
	case OutcomeAnswered:
		c.UpstreamStatus = 0
	}
}

// otherGrant is a judged grant like the world's, of grant and request.
func otherGrant(grant, request string) *GrantEvidence {
	record := worldGrantEvidence()
	record.GrantID, record.RequestID = grant, request
	return record
}

// wantNoFinding fails t when report holds any finding.
func wantNoFinding(t *testing.T, report EvidenceReport) {
	t.Helper()
	if len(report.Findings) > 0 {
		t.Errorf("findings %+v", report.Findings)
	}
}

// TestTheProjectorChecksEachCallAgainstItsGrant joins each call record to its grant record by
// grant_id and the entry of its name, holds a call that may have had an effect to its grant's
// target_resources, and holds each line with no member to what the archive shows of its grant: a
// grant is judged only where a request.judged row of its request records a judge's grant the
// broker applied, and a line with no member is skipped only under a grant the archive shows as
// not judged.
func TestTheProjectorChecksEachCallAgainstItsGrant(t *testing.T) {
	t.Parallel()
	at := inWindow(20)
	only := func(change func(*CallEvidence)) func(w *world) {
		return func(w *world) {
			w.calls = nil
			w.call(at, change)
		}
	}
	twoRepositories := func(w *world) {
		w.grantRecord(worldGeneration, 101).Names[0].TargetResources = TargetResources{"acme/app", "acme/lib"}
		w.scope("ACME_GITHUB_READ").Allow[0].PathPrefix = "/repos/acme/"
		w.calls = nil
		for _, repository := range []string{"acme/app", "acme/lib"} {
			w.call(at, func(c *CallEvidence) {
				c.TargetResources, c.ResolvedResource, c.Allow.PathPrefix = TargetResources{"acme/app", "acme/lib"}, repository, "/repos/acme/"
			})
		}
	}
	offTarget := func(resource string) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) {
			wantFinding(t, r, RuleOffTarget, func(f EvidenceFinding) bool {
				return f.GrantID == fixtureGrant && f.Resource == resource && f.Name == "ACME_GITHUB_READ" && f.DecidedBy == DecidedByJudge
			})
		}
	}
	listed := func(line string, outcome CallOutcome, code string) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) {
			wantNoFinding(t, r)
			if len(r.Calls) != 1 || r.Calls[0].Line != line || r.Calls[0].Outcome != outcome || r.Calls[0].Code != code || r.Calls[0].OnTarget ||
				r.Calls[0].ResolvedResource != "acme/other" {
				t.Errorf("calls %+v; want one %s line of outcome %s off its target", r.Calls, line, outcome)
			}
		}
	}
	notJudged := func(verdict bool, applied Applied) func(w *world) {
		return func(w *world) {
			if verdict {
				w.judgedRow(worldGeneration, 89, inWindow(1), worldOtherReq, applied, "ACME_GITHUB_READ")
			}
			w.personGrantRow(worldGeneration, 90, inWindow(2), worldOtherGrant, worldOtherReq)
			w.memberless(at, worldOtherGrant)
		}
	}
	skipped := func(t *testing.T, _ *world, r EvidenceReport) {
		if len(r.Gaps) > 0 || len(r.Calls) != 1 || reportedGrantOf(r, worldOtherGrant) != nil {
			t.Errorf("the line under a grant no judge decided was not skipped: calls %+v, gaps %+v, grants %+v", r.Calls, r.Gaps, r.Grants)
		}
	}
	memberless := func(grant string) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) {
			wantGap(t, r, RuleLineNoMember, func(g EvidenceGap) bool { return g.GrantID == grant && g.Entry != nil })
		}
	}
	runProjectorRows(t, []projectorRow{
		{name: "a forwarded call on its target, beside a released name of no target kind that is DATADOG_DISPATCH_RUM_READ", exit: 0,
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				if len(r.Calls) != 1 || !r.Calls[0].OnTarget || r.Calls[0].DecidedBy != DecidedByJudge || r.Calls[0].Class != ClassNone ||
					r.Calls[0].GrantID != fixtureGrant || r.Calls[0].PolicyRevision != "42" || r.Calls[0].ResolvedResource != "acme/app" {
					t.Errorf("calls %+v", r.Calls)
				}
				if g := reportedGrantOf(r, fixtureGrant); g == nil || g.Anchor || g.Record == nil || g.PolicyRevision != "42" {
					t.Errorf("grants %+v", r.Grants)
				}
			}},
		{name: "a forwarded call on another resource", exit: 1, change: only(func(c *CallEvidence) { c.ResolvedResource = "acme/other" }),
			check: offTarget("acme/other")},
		{name: "a grant whose GitHub target names two repositories of one account, with a forwarded call on each", exit: 0, change: twoRepositories,
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				if len(r.Calls) != 2 || !r.Calls[0].OnTarget || !r.Calls[1].OnTarget || r.Calls[1].ResolvedResource != "acme/lib" {
					t.Errorf("calls %+v", r.Calls)
				}
			}},
		{name: "a forwarded call on a third repository of that account", exit: 1, change: func(w *world) {
			twoRepositories(w)
			w.call(at, func(c *CallEvidence) {
				c.TargetResources, c.ResolvedResource, c.Allow.PathPrefix = TargetResources{"acme/app", "acme/lib"}, "acme/third", "/repos/acme/"
			})
		}, check: offTarget("acme/third")},
		{name: "a call of outcome unknown off its target", exit: 1, change: only(func(c *CallEvidence) {
			callOutcome(c, OutcomeUnknown)
			c.ResolvedResource = "acme/other"
		}), check: offTarget("acme/other")},
		{name: "a call of outcome failed off its target, as after a failed dial", exit: 0, change: only(func(c *CallEvidence) {
			callOutcome(c, OutcomeFailed)
			c.ResolvedResource = "acme/other"
		}), check: listed("call", OutcomeFailed, "")},
		{name: "a refused TARGET_MISMATCH call", exit: 0, change: only(func(c *CallEvidence) {
			callOutcome(c, OutcomeRefused)
			c.Code, c.ResolvedResource = "TARGET_MISMATCH", "acme/other"
		}), check: listed("refusal", OutcomeRefused, "TARGET_MISMATCH")},
		{name: "a call whose name is not its grant record's", exit: 1, change: only(func(c *CallEvidence) { c.Name = "ACME_GITHUB_WRITE" }),
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantFinding(t, r, RuleNameNotGrants, func(f EvidenceFinding) bool { return f.GrantID == fixtureGrant && f.Name == "ACME_GITHUB_WRITE" })
			}},
		{name: "a call whose fingerprint is not its grant record's", exit: 1, change: only(func(c *CallEvidence) { c.Fingerprint = worldOtherHex }),
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantFinding(t, r, RuleFingerprintNotGrants, func(f EvidenceFinding) bool { return f.DecidedBy == DecidedByJudge })
			}},
		{name: "a call whose target is not its grant record's", exit: 1,
			change: only(func(c *CallEvidence) { c.TargetResources = TargetResources{"acme/app", "acme/lib"} }),
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantFinding(t, r, RuleTargetNotGrants, func(f EvidenceFinding) bool { return f.GrantID == fixtureGrant })
				if hasFinding(r, RuleOffTarget, nil) {
					t.Error("a call on its grant's resource is off its target")
				}
			}},
		{name: "a call whose grant_id no grant record holds", exit: 1, change: only(func(c *CallEvidence) { c.GrantID = worldOtherGrant }),
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantFinding(t, r, RuleNoGrantRecord, func(f EvidenceFinding) bool { return f.GrantID == worldOtherGrant && f.Entry != nil })
			}},
		{name: "a judged name of 512 bytes, which a store of 512-byte names serves", exit: 0, change: func(w *world) {
			long := strings.Repeat("A", 512)
			w.grantRecord(worldGeneration, 101).Names[0].Name = long
			w.scope("ACME_GITHUB_READ").Name = long
			w.calls[0].call.Name = long
		}, check: func(t *testing.T, _ *world, r EvidenceReport) {
			if len(r.Calls) != 1 || len(r.Calls[0].Name) != 512 || r.Calls[0].DecidedBy != DecidedByJudge {
				t.Errorf("calls %+v", r.Calls)
			}
		}},
		{name: "a grant record whose grant_id is not its row's grant", exit: 3,
			change: func(w *world) { w.grantRecord(worldGeneration, 101).GrantID = worldOtherGrant },
			check:  correlationRefused("detail.judge_evidence.grant_id")},
		{name: "a grant record whose request_id is not its row's request", exit: 3,
			change: func(w *world) { w.grantRecord(worldGeneration, 101).RequestID = worldOtherReq },
			check:  correlationRefused("detail.judge_evidence.request_id")},
		{name: "a grant of three names, which the judge, a person and the session at once decided", exit: 0, change: func(w *world) {
			w.grantRecord(worldGeneration, 101).Names = []NameEvidence{
				{Name: "ACME_GITHUB_READ", DecidedBy: DecidedByJudge, Delivery: DeliveryAirlock, Fingerprint: fixtureHex,
					TargetKind: "github-repository", TargetResources: TargetResources{"acme/app"}},
				{Name: "ACME_GITHUB_WRITE", DecidedBy: DecidedByPerson, Delivery: DeliveryAirlock, Fingerprint: worldOtherHex,
					TargetKind: "github-repository", TargetResources: TargetResources{"acme/app"}},
				{Name: "ACME_GITHUB_STATUS", DecidedBy: DecidedByAutomatic, Delivery: DeliveryAirlock, Fingerprint: fixtureHex,
					TargetKind: "github-repository", TargetResources: TargetResources{"acme/app"}},
			}
			w.classes.Scopes = append(w.classes.Scopes, githubScope("ACME_GITHUB_WRITE", worldOtherHex, "/repos/acme/app/", ClassNone),
				githubScope("ACME_GITHUB_STATUS", fixtureHex, "/repos/acme/app/", ClassNone))
			w.call(at, func(c *CallEvidence) { c.Name, c.Fingerprint = "ACME_GITHUB_WRITE", worldOtherHex })
			w.call(at.Add(time.Minute), func(c *CallEvidence) { c.Name = "ACME_GITHUB_STATUS" })
		}, check: func(t *testing.T, _ *world, r EvidenceReport) {
			var decided []DecidedBy
			for _, call := range r.Calls {
				decided = append(decided, call.DecidedBy)
				if call.Class != ClassNone || !call.OnTarget {
					t.Errorf("the call of %s was not classed on its target: %+v", call.Name, call)
				}
			}
			if !slices.Equal(decided, []DecidedBy{DecidedByJudge, DecidedByPerson, DecidedByAutomatic}) {
				t.Errorf("the calls name decided_by %q", decided)
			}
		}},
		{name: "a call line with no member under a judged grant", exit: 2, change: func(w *world) { w.memberless(at, fixtureGrant) },
			check: memberless(fixtureGrant)},
		{name: "a call line with no member whose grant's request.granted event the archive lacks", exit: 2,
			change: func(w *world) { w.memberless(at, worldOtherGrant) }, check: memberless(worldOtherGrant)},
		{name: "a judged grant whose request.granted event holds no judge_evidence", exit: 2,
			change: func(w *world) { w.rowAt(worldGeneration, 101).Evidence.Granted.Evidence = nil },
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantGap(t, r, RuleGrantNoMember, func(g EvidenceGap) bool { return g.GrantID == fixtureGrant })
			}},
		{name: "a line with no member under a grant the archive shows as not judged is skipped", exit: 0, change: notJudged(false, Applied{}),
			check: skipped},
		{name: "a stale judge grant the broker did not apply, then a person's grant of the whole request: its lines are skipped", exit: 0,
			change: notJudged(true, AppliedFalse), check: skipped},
		{name: "a grant whose judge decision has an unknown application and whose lines carry no member", exit: 2,
			change: notJudged(true, AppliedUnknown), check: memberless(worldOtherGrant)},
	})
}

// TestTheProjectorClassifiesByTheAllowRow classes each call under a judged grant by its allow
// row, for its name, its fingerprint and its policy identity, each member of which must equal the
// classification's entry for its revision; holds each released name's permissions to the
// classification by its fingerprint, or by the value version of its release where its
// fingerprint is empty; and holds each grant record's own identity and revisions.
func TestTheProjectorClassifiesByTheAllowRow(t *testing.T) {
	t.Parallel()
	at := inWindow(20)
	classB := func(outcome CallOutcome) func(w *world) {
		return func(w *world) {
			scope := w.scope("ACME_GITHUB_READ")
			scope.Allow = append(scope.Allow, classRow{Method: "POST", Host: "api.github.com", PathPrefix: "/repos/acme/app/issues", Class: "b", Link: worldLink})
			w.calls = nil
			w.call(at, func(c *CallEvidence) {
				c.Method, c.Allow = MethodPost, &AllowRow{Method: "POST", Host: "api.github.com", PathPrefix: "/repos/acme/app/issues"}
				callOutcome(c, outcome)
			})
		}
	}
	classed := func(t *testing.T, _ *world, r EvidenceReport) {
		wantFinding(t, r, RuleRowClass, func(f EvidenceFinding) bool { return f.Name == "ACME_GITHUB_READ" && f.DecidedBy == DecidedByJudge })
		if len(r.Calls) != 1 || r.Calls[0].Class != "b" {
			t.Errorf("calls %+v", r.Calls)
		}
	}
	finding := func(rule EvidenceRule) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) { wantFinding(t, r, rule, nil) }
	}
	callIdentity := func(t *testing.T, _ *world, r EvidenceReport) {
		wantFinding(t, r, RuleIdentityNotClassified, func(f EvidenceFinding) bool { return f.Entry != nil && f.Name == "ACME_GITHUB_READ" })
	}
	released := func(class string) func(w *world) {
		return func(w *world) {
			record := w.grantRecord(worldGeneration, 101)
			record.Names = append(record.Names, NameEvidence{Name: "ACME_LOGS_READ", DecidedBy: DecidedByJudge, Delivery: DeliveryReleased,
				Fingerprint: worldOtherHex, TargetKind: "google-project", TargetResources: TargetResources{"acme-project"}})
			w.classes.Scopes = append(w.classes.Scopes, classScope{Name: "ACME_LOGS_READ", Fingerprints: []string{worldOtherHex}, Allow: []classRow{},
				Permissions: []classPermission{{Name: "logs:read", Class: ClassNone, Link: worldLink}, {Name: "logs:write", Class: class, Link: worldLink}}})
		}
	}
	runProjectorRows(t, []projectorRow{
		{name: "a forwarded call on a row of class none", exit: 0, check: func(t *testing.T, _ *world, r EvidenceReport) {
			if len(r.Calls) != 1 || r.Calls[0].Class != ClassNone || r.Calls[0].Allow == nil {
				t.Errorf("calls %+v", r.Calls)
			}
		}},
		{name: "a forwarded call on a row of class b", exit: 1, change: classB(OutcomeForwarded), check: classed},
		{name: "a call of outcome unknown on a row of class b", exit: 1, change: classB(OutcomeUnknown), check: classed},
		{name: "a refused call on a row of class b", exit: 1, change: classB(OutcomeRefused), check: classed},
		{name: "a failed call on a row of class b", exit: 1, change: classB(OutcomeFailed), check: classed},
		{name: "an answered call on a row of class b", exit: 1, change: classB(OutcomeAnswered), check: classed},
		{name: "an answered call, as the Azure token exchange's, off its target", exit: 1, change: func(w *world) {
			group := TargetResources{worldSubscribe + "/rg-a"}
			record := w.grantRecord(worldGeneration, 101)
			record.Names = append(record.Names, NameEvidence{Name: "ACME_AZURE_READ", DecidedBy: DecidedByJudge, Delivery: DeliveryAirlock,
				Fingerprint: fixtureHex, TargetKind: "azure-resource-group", TargetResources: group})
			w.classes.Scopes = append(w.classes.Scopes, classScope{Name: "ACME_AZURE_READ", Fingerprints: []string{fixtureHex},
				Allow:       []classRow{{Method: "POST", Host: "login.microsoftonline.com", PathPrefix: "/", Class: ClassNone, Link: worldLink}},
				Permissions: []classPermission{{Name: "reader", Class: ClassNone, Link: worldLink}}})
			w.call(at, func(c *CallEvidence) {
				c.Name, c.TargetKind, c.TargetResources, c.ResolvedResource = "ACME_AZURE_READ", "azure-resource-group", group, ""
				c.Method, c.Host, c.ConfinedRoute = MethodPost, "login.microsoftonline.com", ""
				c.Allow = &AllowRow{Method: "POST", Host: "login.microsoftonline.com", PathPrefix: "/"}
				callOutcome(c, OutcomeAnswered)
			})
		}, check: func(t *testing.T, _ *world, r EvidenceReport) {
			wantFinding(t, r, RuleOffTarget, func(f EvidenceFinding) bool { return f.Name == "ACME_AZURE_READ" && f.Resource == "" })
		}},
		{name: "the Azure token exchange by its kind's resource-free confined route is no finding, and names no target resource", exit: 0, change: func(w *world) {
			group := TargetResources{worldSubscribe + "/rg-a"}
			name := &w.grantRecord(worldGeneration, 101).Names[0]
			name.TargetKind, name.TargetResources = "azure-resource-group", group
			w.scope(name.Name).Allow = []classRow{{Method: "POST", Host: "login.microsoftonline.com", PathPrefix: "/", Class: ClassNone, Link: worldLink}}
			w.calls = nil
			w.call(at, func(c *CallEvidence) {
				c.TargetKind, c.TargetResources, c.ResolvedResource = name.TargetKind, group, ""
				c.Method, c.Host, c.ConfinedRoute = MethodPost, "login.microsoftonline.com", "login.microsoftonline.com/{}/oauth2/v2.0/token"
				c.Allow = &AllowRow{Method: "POST", Host: c.Host, PathPrefix: "/"}
				callOutcome(c, OutcomeAnswered)
			})
		}, check: func(t *testing.T, _ *world, r EvidenceReport) {
			wantNoFinding(t, r)
			if len(r.Calls) != 1 || r.Calls[0].OnTarget || r.Calls[0].Outcome != OutcomeAnswered || r.Calls[0].ResolvedResource != "" {
				t.Errorf("calls %+v; want the confined token exchange with on_target false, since it resolves no resource", r.Calls)
			}
		}},
		{name: "a forwarded call on its target's resource by a route no confined route holds", exit: 1,
			change: func(w *world) { w.calls[0].call.ConfinedRoute = "" }, check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantFinding(t, r, RuleOffTarget, func(f EvidenceFinding) bool {
					return f.GrantID == fixtureGrant && f.Resource == "acme/app" && f.Name == "ACME_GITHUB_READ" && f.DecidedBy == DecidedByJudge
				})
				if len(r.Calls) != 1 || !r.Calls[0].OnTarget {
					t.Errorf("calls %+v; want on_target true, since acme/app is among the target's resources", r.Calls)
				}
			}},
		{name: "a row the classification does not hold", exit: 1,
			change: func(w *world) { w.calls[0].call.Allow.PathPrefix = "/repos/acme/" }, check: finding(RuleRowNotClassified)},
		{name: "a forwarded call with no allow row", exit: 1, change: func(w *world) { w.calls[0].call.Allow = nil }, check: finding(RuleNoAllowRow)},
		{name: "a classification that holds the row only for another fingerprint of the name, as after a source tag change", exit: 1,
			change: func(w *world) { w.scope("ACME_GITHUB_READ").Fingerprints = []string{worldOtherHex} }, check: finding(RuleRowNotClassified)},
		{name: "one that holds it only for another profile_file_digest, as after a host added to the kind", exit: 1,
			change: func(w *world) { w.classes.Revisions[0].ProfileFileDigest = worldOtherHex }, check: callIdentity},
		{name: "one whose revisions do not list the call's policy revision", exit: 1,
			change: func(w *world) { w.classes.Revisions[0].Revision = "41" }, check: callIdentity},
		{name: "one that lists it with another snapshot_digest, as after a source tag change of another name", exit: 1,
			change: func(w *world) { w.classes.Revisions[0].SnapshotDigest = "sha256:" + worldOtherHex }, check: callIdentity},
		{name: "one whose entry for the revision differs from the call's policy identity in configuration_digest alone", exit: 1,
			change: func(w *world) { w.classes.Revisions[0].ConfigurationDigest = "sha256:" + worldOtherHex }, check: callIdentity},
		{name: "a released judged name whose permissions are all of class none", exit: 0, change: released(ClassNone)},
		{name: "a released judged name with a permission of class a", exit: 1, change: released("a"),
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantFinding(t, r, RulePermissionClass, func(f EvidenceFinding) bool { return f.Name == "ACME_LOGS_READ" && f.DecidedBy == DecidedByJudge })
			}},
		{name: "a released judged name of an empty fingerprint whose value_version the classification lists of class none", exit: 0,
			check: func(t *testing.T, w *world, r EvidenceReport) {
				if name := w.grantRecord(worldGeneration, 101).Names[1]; name.Fingerprint != "" || name.Delivery != DeliveryReleased {
					t.Fatalf("the world's second name is %+v", name)
				}
			}},
		{name: "a released judged name of an empty fingerprint whose value_version the classification does not list", exit: 1,
			change: func(w *world) { w.rowAt(worldGeneration, 103).Evidence.Release.Values[0].ValueVersion = "3" },
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantFinding(t, r, RulePermissionsUnclassified, func(f EvidenceFinding) bool {
					return f.Name == "DATADOG_DISPATCH_RUM_READ" && f.DecidedBy == DecidedByAutomatic
				})
			}},
		{name: "a call whose grant_revision is not its grant record's policy revision", exit: 1,
			change: func(w *world) { w.calls[0].call.GrantRevision = "41" }, check: finding(RuleGrantRevisionNotGrants)},
		{name: "a call whose grant_revision comes after its own policy revision", exit: 1, change: func(w *world) {
			w.grantRecord(worldGeneration, 101).Policy.Revision = "43"
			w.rowAt(worldGeneration, 101).Evidence.Granted.PolicyRevision = "43"
			w.calls[0].call.GrantRevision = "43"
		}, check: finding(RuleGrantRevisionAfterCall)},
		{name: "an airlock grant whose calls all match but whose own identity differs in configuration_digest alone", exit: 1,
			change: func(w *world) {
				w.grantRecord(worldGeneration, 101).Policy.ConfigurationDigest = "sha256:" + worldOtherHex
			},
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantFinding(t, r, RuleIdentityNotClassified, func(f EvidenceFinding) bool { return f.Entry == nil && f.GrantID == fixtureGrant })
				if hasFinding(r, RuleIdentityNotClassified, func(f EvidenceFinding) bool { return f.Entry != nil }) {
					t.Error("the call's identity, which the classification holds, is a finding")
				}
			}},
		{name: "a grant whose policy revision is not the policy_revision of its request.granted detail", exit: 1,
			change: func(w *world) { w.rowAt(worldGeneration, 101).Evidence.Granted.PolicyRevision = "43" }, check: finding(RulePolicyRevisionNotDetail)},
		{name: "an allow row whose prefix, as the profile states it, is longer than a log line's field", exit: 0, change: func(w *world) {
			prefix := "/repos/acme/app/" + strings.Repeat("a", 300)
			w.scope("ACME_GITHUB_READ").Allow[0].PathPrefix = prefix
			w.calls[0].call.Allow.PathPrefix = prefix
		}, check: func(t *testing.T, _ *world, r EvidenceReport) {
			if len(r.Calls) != 1 || r.Calls[0].Allow == nil || len(r.Calls[0].Allow.PathPrefix) <= 256 || r.Calls[0].Class != ClassNone {
				t.Errorf("calls %+v", r.Calls)
			}
		}},
		{name: "a classification that holds one allow row twice, of class none and then b", exit: 3, change: duplicateRow(ClassNone, "b"),
			check: duplicateRefused},
		{name: "a classification that holds one allow row twice, of class b and then none", exit: 3, change: duplicateRow("b", ClassNone),
			check: duplicateRefused},
	})
}

// consumersClassification is a fixture of the consumer's classification format: revisions as
// policy-head prints them, scopes with fingerprints, allow rows, permissions and value versions,
// and sources with reserved operations.
var consumersClassification = strings.NewReplacer("HEX", fixtureHex, "DIGEST", fixtureDigest, "LINK", worldLink).Replace(`{
  "version": 1,
  "revisions": [
    {
      "configuration_digest": "DIGEST",
      "descriptor_version": 1,
      "identity_version": 1,
      "profile_file_digest": "HEX",
      "profile_generation": "3",
      "revision": "42",
      "snapshot_digest": "DIGEST",
      "validated_at": "2026-12-07T09:00:00.25Z",
      "validated_revision": "42"
    }
  ],
  "scopes": [
    {
      "name": "ACME_GITHUB_READ",
      "fingerprints": ["HEX"],
      "allow": [
        {"method": "GET", "host": "api.github.com", "pathPrefix": "/repos/acme/app/", "class": "none", "link": "LINK"},
        {"method": "DELETE", "host": "api.github.com", "pathPrefix": "/repos/acme/app/git/refs/", "class": "b", "link": "LINK"}
      ],
      "permissions": [{"name": "contents:read", "class": "none", "link": "LINK"}]
    },
    {
      "name": "DATADOG_DISPATCH_RUM_READ",
      "fingerprints": [],
      "allow": [],
      "permissions": [{"name": "rum:read", "class": "none", "link": "LINK"}],
      "value_versions": ["1", "2"]
    }
  ],
  "sources": [
    {
      "name": "ACME_GITHUB",
      "reserved": [
        {"method": "POST", "host": "api.github.com", "path": "/repos/acme/app/forks", "kind": "a", "link": "LINK"},
        {"method": "PUT", "host": "api.github.com", "path": "/repos/acme/app/collaborators/x", "kind": "c", "link": "LINK"}
      ]
    }
  ]
}
`)

// TestTheProjectorReadsTheConsumersClassification reads the consumer-format fixture and checks
// its exact byte hash in the report. Extra members and fields outside their forms exit 3.
func TestTheProjectorReadsTheConsumersClassification(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.classesRaw = []byte(consumersClassification)
	report := w.project()
	wantExit(t, report, 0)
	if sum := sha256.Sum256([]byte(consumersClassification)); report.ClassificationSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("the report names the classification's SHA-256 as %q", report.ClassificationSHA256)
	}
	for _, row := range []struct {
		name, from, to, path, code string
	}{
		{"another member", `"version": 1,`, `"version": 1, "notes": "reviewed",`, "", "unknown member"},
		{"another member of an allow row", `"class": "b", `, `"class": "b", "owner": "acme", `, "scopes[0].allow[1]", "unknown member"},
		{"a reserved kind outside its list", `"kind": "c"`, `"kind": "e"`, "sources[0].reserved[1].kind", "form"},
		{"a class outside its list", `"class": "b"`, `"class": "high"`, "scopes[0].allow[1].class", "form"},
		{"a revision named twice", `"revisions": [`, `"revisions": [` + revisionText(), "", "revision repeated"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.classesRaw = []byte(strings.Replace(consumersClassification, row.from, row.to, 1))
			report := w.project()
			wantExit(t, report, 3)
			if r := report.Refusal; r == nil || r.Record != "classification" || r.Path != row.path || r.Code != row.code {
				t.Errorf("refusal %+v; want %s at %q", r, row.code, row.path)
			}
		})
	}
}

// revisionText is the classification's one revision again, and a comma.
func revisionText() string {
	raw, _ := json.Marshal(classifiedRevision(fixturePolicy()))
	return string(raw) + ","
}

// TestTheProjectorFindsEachGap reports each piece of missing evidence, exit 2: a seq that no line
// accounts for, a process whose lines cover no edge of the window, a release's process with no
// line, an effect whose process no release names, each object listing.txt names that the copy
// lacks or that fails its check, and a generation with no horizon line after the window. A sealed
// generation before the window and a quiet tail are complete.
func TestTheProjectorFindsEachGap(t *testing.T) {
	t.Parallel()
	key := func(gen string, start Cursor) string { return "audit/v1/" + gen + "/" + start.Position() + ".ndjson" }
	failed := func(index int, kind ArchiveFailureKind) func(w *world) {
		return func(w *world) { w.genOf(worldGeneration).failed[index] = kind }
	}
	failedGap := func(gen string, start Cursor, kind ArchiveFailureKind) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) {
			wantGap(t, r, RuleObjectFailed, func(g EvidenceGap) bool { return g.Key == key(gen, start) && g.Kind == kind && g.Generation == gen })
		}
	}
	gap := func(rule EvidenceRule) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) { wantGap(t, r, rule, nil) }
	}
	runProjectorRows(t, []projectorRow{
		{name: "a missing seq", exit: 2, change: func(w *world) { w.call(inWindow(20), func(c *CallEvidence) { c.Seq = 3 }) },
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantGap(t, r, RuleMissingSeq, func(g EvidenceGap) bool { return g.Incarnation == worldIncarnation && g.Seq == 2 })
			}},
		{name: "an incarnation that a grant.used event names with no line", exit: 2,
			change: func(w *world) {
				w.usedRow(worldGeneration, 95, inWindow(3), fixtureGrant, fixtureRequest, true, worldOther)
			},
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantGap(t, r, RuleIncarnationNoLine, func(g EvidenceGap) bool { return g.Incarnation == worldOther })
			}},
		{name: "a forwarded call whose incarnation no grant.used event of its grant names", exit: 2,
			change: func(w *world) { w.dropRow(worldGeneration, 102) }, check: gap(RuleReleaseNoIncarnation)},
		{name: "no line at or before --from and no start line", exit: 2, change: func(w *world) {
			proc := w.procs[worldIncarnation]
			proc.start, proc.marks = nil, proc.marks[1:]
		}, check: gap(RuleNoLineAtFrom)},
		{name: "no line at or after --to and no stop line", exit: 2, change: func(w *world) {
			proc := w.procs[worldIncarnation]
			proc.stop, proc.marks = nil, proc.marks[:1]
		}, check: gap(RuleNoLineAtTo)},
		{name: "an interior index that listing.txt names and the copy lacks", exit: 2, change: failed(2, ArchiveIncomplete),
			check: failedGap(worldGeneration, xc(worldGeneration, 50), ArchiveIncomplete)},
		{name: "the generation's last index taken out of the copy", exit: 2, change: failed(3, ArchiveIncomplete),
			check: failedGap(worldGeneration, xc(worldGeneration, 101), ArchiveIncomplete)},
		{name: "a corrupt copied object", exit: 2, change: failed(2, ArchiveCorrupt), check: failedGap(worldGeneration, xc(worldGeneration, 50), ArchiveCorrupt)},
		{name: "a foreign copied object", exit: 2, change: failed(2, ArchiveForeign), check: failedGap(worldGeneration, xc(worldGeneration, 50), ArchiveForeign)},
		{name: "a whole generation taken out of the copy", exit: 2, change: func(w *world) {
			g := w.gen(worldGeneration2, xc(worldGeneration2, 5), xc(worldGeneration2, 20))
			g.failed[0], g.failed[1] = ArchiveIncomplete, ArchiveIncomplete
			created := w.from.Add(-10 * 24 * time.Hour)
			w.horizon(worldGeneration2, w.from.Add(-w.lookback-30*time.Second), xc(worldGeneration2, 10), created, false, w.from.Add(-w.lookback-time.Minute))
			w.horizon(worldGeneration2, w.from.Add(-30*time.Second), xc(worldGeneration2, 15), created, false, w.from.Add(-time.Minute))
			w.horizon(worldGeneration2, w.to.Add(time.Minute), xc(worldGeneration2, 20), created, false, w.to.Add(30*time.Second))
		}, check: failedGap(worldGeneration2, xc(worldGeneration2, 5), ArchiveIncomplete)},
		{name: "no horizon line of the generation at or after --to", exit: 2,
			change: func(w *world) {
				w.dropHorizons(worldGeneration, func(h worldHorizon) bool { return !h.at.Before(w.to) })
			},
			check: gap(RuleNoHorizonAtTo)},
		{name: "a sealed generation whose rows all come before --from, with its sealed horizon", exit: 0, change: func(w *world) {
			g := w.gen(worldGeneration0, xc(worldGeneration0, 21), xc(worldGeneration0, 25), xc(worldGeneration0, 30))
			g.failed[0] = ArchiveIncomplete
			w.personGrantRow(worldGeneration0, 22, w.from.Add(-90*time.Minute), worldThirdGrant, worldThirdReq)
			w.personGrantRow(worldGeneration0, 30, w.from.Add(-70*time.Minute), worldOtherGrant, worldOtherReq)
			created := w.from.Add(-60 * 24 * time.Hour)
			w.horizon(worldGeneration0, w.from.Add(-w.lookback-30*time.Second), xc(worldGeneration0, 21), created, false, w.from.Add(-w.lookback-time.Minute))
			w.horizon(worldGeneration0, w.from.Add(-time.Hour), xc(worldGeneration0, 30), created, true, w.from.Add(-time.Hour))
		}, check: func(t *testing.T, _ *world, r EvidenceReport) {
			for _, g := range r.Generations {
				if g.Generation == worldGeneration0 && (g.Selects || !g.Complete || !g.Sealed) {
					t.Errorf("the sealed generation reads as %+v", g)
				}
			}
		}},
		{name: "a quiet tail, whose newest row comes before --to and whose horizon comes after it", exit: 0,
			check: func(t *testing.T, w *world, r EvidenceReport) {
				newest := w.rowAt(worldGeneration, 103)
				if !newest.At.Before(w.to) || r.Generations[0].Upper != newest.Cursor.Position() {
					t.Errorf("the quiet tail is not the world's: newest row at %s, generation %+v", newest.At, r.Generations[0])
				}
			}},
	})
}

// TestTheProjectorBoundsItsWindow selects by the window, rule for rule: calls by their log time;
// releases and judged grants by their cursor, above the lower fence of --from and at or below the
// upper fence, each a horizon line's cursor with --padding, or a generation's start or end; older
// judged grants that a selected call or release names as anchors, with their grant record alone;
// and a copy that starts at the index of the first cursor above the lower fence of --from minus
// --lookback.
func TestTheProjectorBoundsItsWindow(t *testing.T) {
	t.Parallel()
	rotation := inWindow(30)
	rotate := func(w *world) {
		w.dropHorizons(worldGeneration, func(h worldHorizon) bool { return !h.at.Before(w.to) })
		created := w.from.Add(-30 * 24 * time.Hour)
		w.horizon(worldGeneration, rotation.Add(time.Minute), xc(worldGeneration, 103), created, true, rotation.Add(time.Minute))
		w.horizon(worldGeneration, w.to.Add(time.Minute), xc(worldGeneration, 103), created, true, w.to.Add(time.Minute))
		w.gen(worldGeneration2, xc(worldGeneration2, 210))
		w.horizon(worldGeneration2, rotation.Add(time.Minute), Cursor{Generation: generationOf(worldGeneration2), Phase: CursorXact}, rotation, false,
			rotation.Add(time.Minute))
		w.horizon(worldGeneration2, w.to.Add(time.Minute), xc(worldGeneration2, 210), rotation, false, w.to.Add(30*time.Second))
		w.judgedRow(worldGeneration2, 200, rotation.Add(5*time.Minute), worldOtherReq, AppliedTrue, "ACME_GITHUB_READ")
		w.grantedRow(worldGeneration2, 201, rotation.Add(6*time.Minute), "42", otherGrant(worldOtherGrant, worldOtherReq))
		w.usedRow(worldGeneration2, 202, rotation.Add(6*time.Minute), worldOtherGrant, worldOtherReq, true, worldIncarnation)
		w.call(rotation.Add(10*time.Minute), func(c *CallEvidence) { c.GrantID = worldOtherGrant })
	}
	fresh := func(w *world) {
		created := w.from.Add(-w.lookback + 30*time.Minute)
		w.dropHorizons(worldGeneration, func(h worldHorizon) bool { return h.at.Before(created) })
		for i := range w.horizons {
			w.horizons[i].line.CreatedAt = created
		}
		g := w.genOf(worldGeneration)
		delete(g.failed, 0)
		legacy := otherGrant(worldThirdGrant, worldThirdReq)
		legacy.Policy.Revision = "40"
		g.rows = append(g.rows, ArchiveRow{Cursor: Cursor{Generation: g.id, Phase: CursorLegacy, AuditID: 3}, At: created,
			Evidence: RowEvidence{Kind: KindRequestGranted, RequestID: worldThirdReq, GrantID: worldThirdGrant,
				Granted: &GrantedEvidence{PolicyRevision: "40", Evidence: legacy}}})
	}
	// oldGrant is a judged grant of worldOtherGrant above the lookback's fence and below the
	// window's, at x40 of the world's generation, with its request.judged row at x39.
	oldGrant := func(w *world, revision string) {
		record := otherGrant(worldOtherGrant, worldOtherReq)
		record.Policy.Revision = revision
		w.judgedRow(worldGeneration, 39, w.from.Add(-50*time.Minute), worldOtherReq, AppliedTrue, "ACME_GITHUB_READ")
		w.grantedRow(worldGeneration, 40, w.from.Add(-49*time.Minute), revision, record)
	}
	anchored := func(t *testing.T, _ *world, r EvidenceReport) {
		if g := reportedGrantOf(r, worldOtherGrant); g == nil || !g.Anchor || g.Record == nil {
			t.Errorf("the old grant is not an anchor: %+v", r.Grants)
		}
	}
	notReported := func(grant string) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) {
			if reportedGrantOf(r, grant) != nil {
				t.Errorf("the grant %s is reported: %+v", grant, r.Grants)
			}
		}
	}
	listed := func(grants ...string) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) {
			for _, grant := range grants {
				if g := reportedGrantOf(r, grant); g == nil || g.Anchor {
					t.Errorf("the grant %s is not selected: %+v", grant, r.Grants)
				}
			}
		}
	}
	lookback24h := func(w *world) {
		w.lookback = 24 * time.Hour
		w.horizons[0].at, w.horizons[0].line.CompleteThrough = w.from.Add(-w.lookback-30*time.Second), w.from.Add(-w.lookback-time.Minute)
		start := w.from.Add(-w.lookback - time.Minute)
		w.procs[worldIncarnation].start = &start
		record := otherGrant(worldOtherGrant, worldOtherReq)
		w.judgedRow(worldGeneration, 29, w.from.Add(-20*time.Hour), worldOtherReq, AppliedTrue, "ACME_GITHUB_READ")
		w.grantedRow(worldGeneration, 30, w.from.Add(-20*time.Hour), "42", record)
		w.usedRow(worldGeneration, 31, w.from.Add(-20*time.Hour), worldOtherGrant, worldOtherReq, true, worldIncarnation)
		w.call(inWindow(20), func(c *CallEvidence) { c.GrantID = worldOtherGrant })
	}
	runProjectorRows(t, []projectorRow{
		{name: "a held transaction delays the exporter past --padding before --from, and an old unreferenced grant committed in that delay is not classed",
			exit: 2, change: func(w *world) {
				w.horizons[1].line.CompleteThrough = w.from.Add(-10 * time.Minute)
				record := otherGrant(worldOtherGrant, worldOtherReq)
				record.Policy.Revision = "40"
				w.judgedRow(worldGeneration, 69, w.from.Add(-9*time.Minute), worldOtherReq, AppliedTrue, "ACME_GITHUB_READ")
				w.grantedRow(worldGeneration, 70, w.from.Add(-8*time.Minute), "40", record)
			}, check: func(t *testing.T, w *world, r EvidenceReport) {
				wantGap(t, r, RuleNoLowerFence, func(g EvidenceGap) bool { return g.Generation == worldGeneration })
				wantNoFinding(t, r)
				notReported(worldOtherGrant)(t, w, r)
			}},
		{name: "a generation rotated inside the window, whose horizon line names its created_at, is fenced at its start", exit: 0, change: rotate,
			check: func(t *testing.T, w *world, r EvidenceReport) {
				listed(worldOtherGrant)(t, w, r)
				start := Cursor{Generation: generationOf(worldGeneration2), Phase: CursorXact}
				if len(r.Generations) != 2 || r.Generations[1].Lower != start.Position() || r.Generations[0].Upper != xc(worldGeneration, 103).Position() {
					t.Errorf("generations %+v", r.Generations)
				}
			}},
		{name: "the same with the new generation's horizon lines taken out", exit: 2, change: func(w *world) {
			rotate(w)
			w.dropHorizons(worldGeneration2, func(worldHorizon) bool { return true })
		}, check: func(t *testing.T, _ *world, r EvidenceReport) {
			wantGap(t, r, RuleNoLowerFence, func(g EvidenceGap) bool { return g.Generation == worldGeneration2 })
		}},
		{name: "a fresh database whose initial generation was created after --from minus --lookback is fenced at the start of its transaction rows",
			exit: 0, change: fresh, check: func(t *testing.T, w *world, r EvidenceReport) {
				notReported(worldThirdGrant)(t, w, r)
				start := Cursor{Generation: generationOf(worldGeneration), Phase: CursorXact}
				if r.Generations[0].Lookback != start.Position() {
					t.Errorf("generations %+v", r.Generations)
				}
			}},
		{name: "the fresh database with its horizon lines taken out", exit: 2, change: func(w *world) {
			fresh(w)
			w.dropHorizons(worldGeneration, func(worldHorizon) bool { return true })
		}, check: func(t *testing.T, _ *world, r EvidenceReport) { wantGap(t, r, RuleNoUpperFence, nil) }},
		{name: "a rotation whose transaction starts before --to and waits for a writer that commits after --to plus --padding", exit: 2,
			change: func(w *world) {
				w.dropHorizons(worldGeneration, func(h worldHorizon) bool { return !h.at.Before(w.to) })
				created, held := w.from.Add(-30*24*time.Hour), w.to.Add(-10*time.Minute)
				w.horizon(worldGeneration, w.to.Add(time.Minute), xc(worldGeneration, 103), created, false, held)
				w.horizon(worldGeneration, w.to.Add(4*time.Minute), xc(worldGeneration, 103), created, false, held)
				w.horizon(worldGeneration, w.to.Add(7*time.Minute), xc(worldGeneration, 103), created, true, w.to.Add(7*time.Minute))
				// The rotation's generation, which commits after the writer, holds no exported row.
				w.horizon(worldGeneration2, w.to.Add(7*time.Minute), Cursor{Generation: generationOf(worldGeneration2), Phase: CursorXact},
					w.to.Add(-5*time.Minute), false, w.to.Add(7*time.Minute))
			}, check: func(t *testing.T, _ *world, r EvidenceReport) {
				wantGap(t, r, RuleNoUpperFence, func(g EvidenceGap) bool { return g.Generation == worldGeneration })
			}},
		{name: "an anchor grant whose release before the lower fence would be a finding and whose release in the window passes", exit: 0,
			change: func(w *world) {
				oldGrant(w, "42")
				w.usedRow(worldGeneration, 45, w.from.Add(-45*time.Minute), worldOtherGrant, worldOtherReq, false, "",
					ReleasedValue{Name: "DATADOG_DISPATCH_RUM_READ", ValueVersion: "3"})
				w.usedRow(worldGeneration, 95, inWindow(3), worldOtherGrant, worldOtherReq, false, "",
					ReleasedValue{Name: "DATADOG_DISPATCH_RUM_READ", ValueVersion: "2"})
			}, check: anchored},
		{name: "a judged grant whose transaction inserts its rows before --from and commits after it is selected by its cursor", exit: 0,
			change: func(w *world) {
				w.rowAt(worldGeneration, 100).At = w.from.Add(-3 * time.Minute)
				w.rowAt(worldGeneration, 101).At = w.from.Add(-2 * time.Minute)
			}, check: listed(fixtureGrant)},
		{name: "rows whose at values do not follow their cursor order are selected by cursor and none is lost", exit: 0,
			change: func(w *world) {
				w.grantedRow(worldGeneration, 96, inWindow(40), "42", otherGrant(worldOtherGrant, worldOtherReq))
				w.grantedRow(worldGeneration, 97, w.from.Add(-3*time.Minute), "42", otherGrant(worldThirdGrant, worldThirdReq))
			}, check: listed(fixtureGrant, worldOtherGrant, worldThirdGrant)},
		{name: "a copy that starts at an index chosen by row time, which leaves out a row above the lower fence", exit: 2,
			change: func(w *world) {
				oldGrant(w, "42")
				w.genOf(worldGeneration).failed[1] = ArchiveIncomplete
			}, check: func(t *testing.T, _ *world, r EvidenceReport) { wantGap(t, r, RuleObjectFailed, nil) }},
		{name: "a call in the window whose grant was committed 20 hours before --from, with --lookback 24h, is joined", exit: 0,
			change: lookback24h, check: func(t *testing.T, w *world, r EvidenceReport) {
				anchored(t, w, r)
				if len(r.Calls) != 2 || r.Calls[1].GrantID != worldOtherGrant || r.Calls[1].DecidedBy != DecidedByJudge {
					t.Errorf("calls %+v", r.Calls)
				}
			}},
		{name: "the same with the copy starting after that grant", exit: 2, change: func(w *world) {
			lookback24h(w)
			w.genOf(worldGeneration).failed[1] = ArchiveIncomplete
		}, check: func(t *testing.T, _ *world, r EvidenceReport) {
			wantGap(t, r, RuleGrantNotInCopy, func(g EvidenceGap) bool { return g.GrantID == worldOtherGrant })
		}},
		{name: "a grant committed in the window with no call is listed", exit: 0,
			change: func(w *world) {
				w.grantedRow(worldGeneration, 96, inWindow(30), "42", otherGrant(worldOtherGrant, worldOtherReq))
			},
			check: listed(worldOtherGrant)},
		{name: "a call outside the window is not reported", exit: 0, change: func(w *world) { w.call(w.from.Add(-30*time.Minute), nil) },
			check: func(t *testing.T, w *world, r EvidenceReport) {
				if len(r.Calls) != 1 || r.Calls[0].Time.Before(w.from) {
					t.Errorf("calls %+v", r.Calls)
				}
			}},
		{name: "an old judged grant that the copy holds and that no selected call or release names, whose call would be a finding, is not reported",
			exit: 0, change: func(w *world) {
				oldGrant(w, "40")
				w.call(w.from.Add(-30*time.Minute), func(c *CallEvidence) {
					c.GrantID, c.Policy.Revision, c.GrantRevision, c.ResolvedResource = worldOtherGrant, "40", "40", "acme/other"
				})
			}, check: notReported(worldOtherGrant)},
		{name: "an old judged grant that a selected call names is joined and classed, and that call on a row of class b", exit: 1,
			change: func(w *world) {
				oldGrant(w, "42")
				w.usedRow(worldGeneration, 41, w.from.Add(-49*time.Minute), worldOtherGrant, worldOtherReq, true, worldIncarnation)
				scope := w.scope("ACME_GITHUB_READ")
				scope.Allow = append(scope.Allow, classRow{Method: "POST", Host: "api.github.com", PathPrefix: "/repos/acme/app/issues", Class: "b", Link: worldLink})
				w.call(inWindow(20), func(c *CallEvidence) {
					c.GrantID, c.Method = worldOtherGrant, MethodPost
					c.Allow = &AllowRow{Method: "POST", Host: "api.github.com", PathPrefix: "/repos/acme/app/issues"}
				})
			}, check: func(t *testing.T, w *world, r EvidenceReport) {
				anchored(t, w, r)
				wantFinding(t, r, RuleRowClass, func(f EvidenceFinding) bool { return f.GrantID == worldOtherGrant && f.DecidedBy == DecidedByJudge })
			}},
		{name: "a release in the window of an old grant selects that grant as an anchor", exit: 0, change: func(w *world) {
			oldGrant(w, "42")
			w.usedRow(worldGeneration, 95, inWindow(3), worldOtherGrant, worldOtherReq, false, "",
				ReleasedValue{Name: "DATADOG_DISPATCH_RUM_READ", ValueVersion: "2"})
		}, check: anchored},
	})
}

// TestTheProjectorReadsRevisionLines holds each selected record's policy identity to the broker:
// policy revision lines of its revision the log holds; a revision with none stands on its records'
// identity, and the report lists each identity the selected records carry, also on exit 1.
func TestTheProjectorReadsRevisionLines(t *testing.T) {
	t.Parallel()
	retired := fixturePolicy()
	retired.Revision, retired.SnapshotDigest = "41", "sha256:"+worldOtherHex
	serving := func(classified bool) func(w *world) {
		return func(w *world) {
			w.grantRecord(worldGeneration, 101).Policy = retired
			w.rowAt(worldGeneration, 101).Evidence.Granted.PolicyRevision = "41"
			w.calls[0].call.Policy, w.calls[0].call.GrantRevision = retired, "41"
			// The revision that replaces P inside the window is logged; P itself was published
			// before the copied entries.
			w.revisionLine(inWindow(30), fixturePolicy())
			if classified {
				w.classes.Revisions = append(w.classes.Revisions, classifiedRevision(retired))
			}
		}
	}
	lists := func(t *testing.T, _ *world, r EvidenceReport) {
		if !slices.Contains(r.Identities, retired) {
			t.Errorf("the report does not list the retired identity: %+v", r.Identities)
		}
	}
	runProjectorRows(t, []projectorRow{
		{name: "a record whose policy identity differs from the broker: policy revision line of the same revision", exit: 1, change: func(w *world) {
			logged := fixturePolicy()
			logged.ConfigurationDigest = "sha256:" + worldOtherHex
			w.revisionLine(w.from.Add(-20*time.Minute), logged)
		}, check: func(t *testing.T, _ *world, r EvidenceReport) { wantFinding(t, r, RuleIdentityNotRevisionLine, nil) }},
		{name: "a record whose policy identity equals its revision line", exit: 0,
			change: func(w *world) { w.revisionLine(w.from.Add(-20*time.Minute), fixturePolicy()) },
			check: func(t *testing.T, _ *world, r EvidenceReport) {
				if !slices.Equal(r.Identities, []PolicyIdentity{fixturePolicy()}) {
					t.Errorf("identities %+v", r.Identities)
				}
			}},
		{name: "a revision published before the copied entries and retired inside the window, with no line, that the classification holds",
			exit: 0, change: serving(true), check: lists},
		{name: "the same revision, which the classification lacks", exit: 1, change: serving(false), check: lists},
	})
}

// TestOnlyTheTwoExceptionsSkipTheTarget: of the judged names with no target kind, only R12's two
// exceptions, by their own names, get no finding; a profile of either source is no exception.
func TestOnlyTheTwoExceptionsSkipTheTarget(t *testing.T) {
	t.Parallel()
	airlock := func(name string) func(w *world) {
		return func(w *world) {
			w.grantRecord(worldGeneration, 101).Names = []NameEvidence{{Name: name, DecidedBy: DecidedByJudge, Delivery: DeliveryAirlock, Fingerprint: fixtureHex}}
			w.classes.Scopes = append(w.classes.Scopes, classScope{Name: name, Fingerprints: []string{fixtureHex},
				Allow:       []classRow{{Method: "GET", Host: "probe.example.com", PathPrefix: "/", Class: ClassNone, Link: worldLink}},
				Permissions: []classPermission{{Name: "probe", Class: ClassNone, Link: worldLink}}})
			w.calls = nil
			w.call(inWindow(20), func(c *CallEvidence) {
				c.Name, c.TargetKind, c.TargetResources, c.ResolvedResource, c.ConfinedRoute = name, "", nil, "", ""
				c.Host, c.Allow = "probe.example.com", &AllowRow{Method: "GET", Host: "probe.example.com", PathPrefix: "/"}
			})
		}
	}
	released := func(name string) func(w *world) {
		return func(w *world) {
			w.grantRecord(worldGeneration, 101).Names = []NameEvidence{{Name: name, DecidedBy: DecidedByJudge, Delivery: DeliveryReleased}}
			w.rowAt(worldGeneration, 103).Evidence.Release.Values[0].Name = name
			w.scope("DATADOG_DISPATCH_RUM_READ").Name = name
			w.calls = nil
		}
	}
	noTarget := func(name string) func(*testing.T, *world, EvidenceReport) {
		return func(t *testing.T, _ *world, r EvidenceReport) {
			wantFinding(t, r, RuleNoTargetKind, func(f EvidenceFinding) bool { return f.Name == name && f.DecidedBy == DecidedByJudge })
		}
	}
	runProjectorRows(t, []projectorRow{
		{name: "a judged AIRLOCK_JUDGE_PROBE with no target kind", exit: 0, change: airlock("AIRLOCK_JUDGE_PROBE")},
		{name: "a judged DATADOG_DISPATCH_RUM_READ with no target kind", exit: 0, change: released("DATADOG_DISPATCH_RUM_READ")},
		{name: "a judged profile of the probe's source with no target kind", exit: 1, change: airlock("airlock.judge-probe"),
			check: noTarget("airlock.judge-probe")},
		{name: "a judged profile of the Datadog source with no target kind", exit: 1, change: released("datadog.dispatch-rum-read"),
			check: noTarget("datadog.dispatch-rum-read")},
		{name: "a judged source of neither exception with no target kind", exit: 1, change: airlock("ACME_PROBE_READ"), check: noTarget("ACME_PROBE_READ")},
	})
}

// TestTheProjectorReadsTheCapturedLogEntries reads testdata/calls.json, the broker's entries as
// `gcloud logging read --format=json` wrote them, in the --calls file beside the window's own
// lines: the airlock's call line of a grant no judge decided, which holds no member, is skipped
// where the archive shows its grant as not judged and is missing evidence where the archive holds
// no grant record of it or shows it judged; the edge request lines are no evidence line.
func TestTheProjectorReadsTheCapturedLogEntries(t *testing.T) {
	t.Parallel()
	captured, err := capturedEntries()
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	capturedWorld := func(t *testing.T) *world {
		w := newWorldAt(t, from, from.Add(30*time.Minute))
		for _, xact := range []uint64{100, 101, 102, 103} {
			w.dropRow(worldGeneration, xact)
		}
		w.calls = nil
		w.extra = captured
		return w
	}
	for _, row := range []struct {
		name   string
		change func(w *world)
		exit   int
	}{
		{"a person's grant", func(w *world) {
			w.personGrantRow(worldGeneration, 101, from.Add(time.Minute), fixtureGrant, fixtureRequest)
		}, 0},
		{"no grant record", func(*world) {}, 2},
		{"a grant the judge decided", func(w *world) {
			w.judgedRow(worldGeneration, 100, from.Add(time.Minute), fixtureRequest, AppliedTrue, "ACME_GITHUB_READ")
			w.personGrantRow(worldGeneration, 101, from.Add(time.Minute), fixtureGrant, fixtureRequest)
		}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := capturedWorld(t)
			row.change(w)
			report := w.project()
			wantExit(t, report, row.exit)
			if len(report.Calls) != 0 {
				t.Errorf("the captured call line, of no member, is reported as a call: %+v", report.Calls)
			}
			if row.exit == 2 {
				wantGap(t, report, RuleLineNoMember, func(g EvidenceGap) bool { return g.GrantID == fixtureGrant && g.Entry != nil && *g.Entry == 0 })
				// A judged grant with no member is a gap of its own; the edge request lines are none.
				for _, g := range report.Gaps {
					if g.GrantID != fixtureGrant || g.Rule != RuleLineNoMember && g.Rule != RuleGrantNoMember {
						t.Errorf("gap %+v; want the captured call line's and its grant's alone", g)
					}
				}
			}
		})
	}
}

// TestTheProjectorReadsTheCapturedListing reads testdata/listing-captured.txt, a flat `gcloud
// storage ls` listing: each line parses to its object. A listing that holds a line that is no
// gs:// object URL, as a --recursive listing's header, its blank line or a prefix, is an input
// outside its form: the report refuses it, exit 3, and names listing.txt and none of its text.
func TestTheProjectorReadsTheCapturedListing(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/listing-captured.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		object, err := ParseListingLine(line)
		if err != nil || object.Bucket != "example-bucket" || !strings.HasPrefix(object.Name, "in/ACME-1/run-1/notes-") {
			t.Errorf("the captured line %q parses to %+v, %v", line, object, err)
		}
	}
	if report := newWorld(t).project(); report.Exit != 0 {
		t.Fatalf("the world with its listing whole exits %d", report.Exit)
	}
	for _, line := range []string{"gs://example-bucket/audit/v1/:", "", "gs://example-bucket/audit/v1/"} {
		_, err := ParseListingLine(line)
		var form *EvidenceFormError
		if !errors.As(err, &form) {
			t.Fatalf("the line %q is read as %v", line, err)
		}
		w := newWorld(t)
		w.listing = form
		report := w.project()
		wantExit(t, report, 3)
		encoded, _ := json.Marshal(report)
		if report.Refusal == nil || report.Refusal.Record != "listing.txt" || bytes.Contains(encoded, []byte("example-bucket")) {
			t.Errorf("the refusal of %q reads %s", line, encoded)
		}
	}
}
