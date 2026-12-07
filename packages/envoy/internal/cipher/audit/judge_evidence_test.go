package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
	}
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
	"policy-name":        {stringType, []string{`"ACME_GITHUB_READ"`, `"A"`, `"github.legion"`, `"datadog.acme.read-only"`}, []string{`""`, `"acme_github"`, `"ACME__READ"`, `"ACME_"`, `"_ACME"`, `"1ACME"`, `"github"`, `"github.Legion"`, `"github.-x"`, `"github..x"`, `"x.y-"`}},
	"decided-by":         {stringType, []string{`"judge"`, `"person"`, `"automatic"`}, []string{`"Judge"`, `"model"`, `""`}},
	"delivery":           {stringType, []string{`"airlock"`, `"released"`}, []string{`"release"`, `""`}},
	"target-kind":        {stringType, []string{`"github-repository"`, `"azure-resource-group"`, `"google-project"`, `"tailscale-device"`}, []string{`"github"`, `""`}},
	"method":             {stringType, []string{`"GET"`, `"OPTIONS"`, `"OTHER"`}, []string{`"PROPFIND"`, `"get"`, `"CONNECT"`, `""`}},
	"outcome":            {stringType, []string{`"forwarded"`, `"unknown"`, `"refused"`, `"failed"`, `"answered"`}, []string{`"allowed"`, `""`}},
	"call-verdict":       {stringType, []string{`"granted"`, `"denied"`, `"person"`, `"failed"`}, []string{`"grant"`, `""`}},
	"confined-route":     {stringType, []string{`"api.github.com/repos/{}/{}"`, `"api.tailscale.com/api/v2/device/{}/routes"`}, []string{`"api.github.com/graphql"`, `"api.github.com/repos/acme/app"`, `""`}},
	"target-resource":    {stringType, []string{`"acme/app"`, `"00000000-0000-4000-8000-000000000002/rg-1"`, `"acme-project"`, `"node-1"`}, []string{`"Acme/app"`, `"acme/app/x"`, `""`, `"/rg-1"`}},
	"host":               {stringType, []string{`"api.github.com"`, `"localhost"`}, []string{`"API.github.com"`, `"api.github.com:443"`, `"10.0.0.1"`, `"*.github.com"`, `""`, `"-a.com"`}},
	"allow-method":       {stringType, []string{`"GET"`, `"VERSION-CONTROL"`}, []string{`"get"`, `"GET "`, `""`, `"-GET"`}},
	"allow-host":         {stringType, []string{`"API.GitHub.com"`, `"api.github.com"`}, []string{`"*.github.com"`, `"api.github.com/x"`, `""`}},
	"path-prefix":        {stringType, []string{`"/"`, `"/repos/acme/app/"`, `"/a~b(c)%41"`}, []string{`"repos/acme"`, `"/a b"`, `"/a\u00e9"`, `"/` + strings.Repeat("a", 256) + `"`, `""`}},
	"code":               {stringType, []string{`"TARGET_MISMATCH"`, `"HTTP_502"`}, []string{`"target_mismatch"`, `"_X"`, `""`, `"TARGET-MISMATCH"`}},
	"status":             {intType, []string{`100`, `200`, `599`}, []string{`99`, `600`, `"200"`, `200.0`}},
	"call-seq":           {intType, []string{`1`, `9007199254740993`}, []string{`0`, `-1`, `1.5`, `"1"`}},
	"last-seq":           {intType, []string{`0`, `12`}, []string{`-1`, `-0`, `0.0`, `"0"`}},
	"value-version":      {stringType, []string{`"1"`, `"memory-2"`, `"a1b2c3d4-0000-4000-8000-000000000001"`}, []string{`""`, `"-1"`, `"v 1"`, `"v/1"`, `"` + strings.Repeat("1", 65) + `"`}},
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

// TestTheProjectorRefusesAnUnsafeRecord holds the schema's rows at the readers the projector reads
// through: an archived row's grant record (InspectProjectionEvidence) and a log line's call record
// (ReadEvidenceEntries) are each refused for an unknown member, an issue key outside its form, a
// resolved_resource that holds a GitHub token's shape, a method outside its list, a member named
// twice or in another case, and a fixed field that holds a credential's shape, which the archive's
// own redaction marks: each is an *EvidenceFormError naming the record and the member, and holding
// none of the values. The archive verifier's scan of each row still passes, since a field's form
// is no fault of the row's JSON: the projector, reading the row's evidence once the row verified,
// is what refuses it (exit 3).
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
// each read whole and in pieces.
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
	for _, row := range rows {
		for _, size := range []int{len(row), 3} {
			_, evidence, err := InspectProjectionEvidence(ProjectionVersion1, shortJSONReader{bytes.NewReader(row), size})
			if err != nil || evidence.Err() != nil {
				t.Fatalf("a row with caller text beside its evidence was refused: %v, %v", err, evidence.Err())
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
	if bytes.Contains(read.Bytes(), []byte("sentinel")) {
		t.Fatalf("what the readers hand the projector holds the sentinel: %s", read.Bytes())
	}
	if !bytes.Contains(read.Bytes(), []byte(fixtureIncarnation)) || !bytes.Contains(read.Bytes(), []byte("ACME-1")) {
		t.Fatal("the readers handed no evidence at all, so the sentinel's absence shows nothing")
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
