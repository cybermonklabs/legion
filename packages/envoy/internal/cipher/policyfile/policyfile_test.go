package policyfile

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// storedScope is a GitHub scope as the store holds one: the conversion's form, its value written.
const storedScope = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read"},"value":"token"}`

func TestPolicyFileStrictDecode(t *testing.T) {
	const valid = `{"format":"cipher-policy/1","policies":[{"id":"widgets/read","text":"permit(principal,action,resource);"}]}`
	file, err := Decode(strings.NewReader(valid))
	if err != nil || len(file.Policies) != 1 || file.Policies[0].ID != "widgets/read" || file.Policies[0].Text != "permit(principal,action,resource);" {
		t.Fatalf("Decode(valid) = %+v, %v", file, err)
	}
	for name, input := range map[string]string{
		"unknown field":         `{"format":"cipher-policy/1","via":"page"}`,
		"derived policy field":  `{"format":"cipher-policy/1","policies":[{"id":"p","text":"permit(principal,action,resource);","effect":"permit"}]}`,
		"unknown removal field": `{"format":"cipher-policy/1","remove":{"rules":["p"]}}`,
		"second object":         valid + ` {}`,
		"wrong format":          `{"format":"cipher-policy/2"}`,
		"missing format":        `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode(strings.NewReader(input)); err == nil {
				t.Fatal("invalid policy file was accepted")
			}
		})
	}
}

func TestPolicySubmissionStrictDecode(t *testing.T) {
	const valid = `{"format":"cipher-policy/1","via":"command","remove":{"policies":["widgets/read"]}}`
	sub, err := DecodeSubmission(strings.NewReader(valid))
	if err != nil || sub.Via != "command" || len(sub.Remove.Policies) != 1 || sub.Remove.Policies[0] != "widgets/read" {
		t.Fatalf("DecodeSubmission(valid) = %+v, %v", sub, err)
	}
	for _, input := range []string{
		`{"format":"cipher-policy/1","via":"page"}`,
		`{"format":"cipher-policy/1","via":"api","revision":"4"}`,
		`{"format":"cipher-policy/1","via":"api","extra":1}`,
		valid + ` {}`,
	} {
		if _, err := DecodeSubmission(strings.NewReader(input)); err == nil {
			t.Errorf("invalid submission accepted: %s", input)
		}
	}
}

// TestPolicyFileNamesAreExact: every name of a policy file, from the file's own to the tags of a
// credential, is read only as it is spelled and written once, by both readers, and a refusal names it
// by its path. The control is the same file, which holds each name right.
func TestPolicyFileNamesAreExact(t *testing.T) {
	const valid = `"credentials":[{"name":"APP","store_id":"stores/app","attributes":{"kind":"github-app","owner":"ada@example.com",` +
		`"tier":"agent","admin":true,"accounts":["acme"],"app_id":"321","legacy":{"type":"github-app","proxy":"github"}}}],` +
		`"profiles":[{"name":"WIDGETS_READ","credential":"APP","github":` + storedScope + `}],` +
		`"policies":[{"id":"widgets/read","text":"permit(principal,action,resource);"}],"remove":{"policies":["widgets/old"]}}`
	read := func(members string) (fileErr, submissionErr error) {
		_, fileErr = Decode(strings.NewReader(`{"format":"cipher-policy/1",` + members))
		_, submissionErr = DecodeSubmission(strings.NewReader(`{"format":"cipher-policy/1","via":"api",` + members))
		return fileErr, submissionErr
	}
	if fileErr, submissionErr := read(valid); fileErr != nil || submissionErr != nil {
		t.Fatalf("the file with each name right is refused: %v, and as an API submission %v", fileErr, submissionErr)
	}
	for _, row := range []struct{ right, wrong, want string }{
		{`"profiles":[`, `"Profiles":[`, `unknown field "Profiles"`},
		{`"policies":[{`, `"policies":[],"policies":[{`, `field "policies" is written twice`},
		{`"admin":true`, `"Admin":true`, `unknown field "Admin" in credentials.0.attributes`},
		{`"admin":true`, `"admin":true,"admin":false`, `field "admin" is written twice in credentials.0.attributes`},
		{`"admin":true`, `"admin":true,"Admin":false`, `unknown field "Admin" in credentials.0.attributes`},
		{`"proxy":"github"`, `"Proxy":"github"`, `unknown field "Proxy" in credentials.0.attributes.legacy`},
		{`"proxy":"github"`, `"proxi":"github"`, `unknown field "proxi" in credentials.0.attributes.legacy`},
		{`"proxy":"github"`, `"proxy":"other","proxy":"github"`, `field "proxy" is written twice in credentials.0.attributes.legacy`},
		{`"credential":"APP"`, `"Credential":"APP"`, `unknown field "Credential" in profiles.0`},
		{`"credential":"APP"`, `"credential":"OTHER","credential":"APP"`, `field "credential" is written twice in profiles.0`},
		{`"text":`, `"Text":`, `unknown field "Text" in policies.0`},
		{`"id":"widgets/read"`, `"id":"widgets/other","id":"widgets/read"`, `field "id" is written twice in policies.0`},
		{`"policies":["widgets/old"]`, `"Policies":["widgets/old"]`, `unknown field "Policies" in remove`},
		{`"policies":["widgets/old"]`, `"policies":[],"policies":["widgets/old"]`, `field "policies" is written twice in remove`},
	} {
		t.Run(row.wrong, func(t *testing.T) {
			wrong := strings.Replace(valid, row.right, row.wrong, 1)
			if wrong == valid {
				t.Fatalf("the file does not hold %s", row.right)
			}
			fileErr, submissionErr := read(wrong)
			for what, err := range map[string]error{"the file": fileErr, "the API submission": submissionErr} {
				if err == nil || !strings.HasSuffix(err.Error(), row.want) {
					t.Errorf("%s answers %v; want a refusal ending %s", what, err, row.want)
				}
			}
		})
	}
}

func TestOwnerInputCannotCarryConversionProvenance(t *testing.T) {
	profile := func(extra string) string {
		return `"profiles":[{"name":"APP.read","credential":"APP","github":{},"allow":null,"proxy_kind":"","tier":"human"` + extra + `}]`
	}
	for _, tc := range []struct {
		name, extra string
		refused     bool
	}{
		{"both", `,"converted_digest":"d","converted_content":"c"`, true},
		{"digest alone", `,"converted_digest":"d"`, true},
		{"content alone", `,"converted_content":"c"`, true},
		{"neither", ``, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Decode(strings.NewReader(`{"format":"cipher-policy/1",` + profile(tc.extra) + `}`)); (err != nil) != tc.refused {
				t.Errorf("a file: %v; want refused %v", err, tc.refused)
			}
			if _, err := DecodeSubmission(strings.NewReader(`{"format":"cipher-policy/1","via":"api",` + profile(tc.extra) + `}`)); (err != nil) != tc.refused {
				t.Errorf("an API submission: %v; want refused %v", err, tc.refused)
			}
		})
	}
}

func TestAnExportCanBeSentBack(t *testing.T) {
	stored := File{Format: Format, Profiles: []policyrev.ProfileRow{{
		Name: "APP.read", Credential: "APP", GitHub: json.RawMessage(storedScope), Tier: "human",
		ConvertedDigest: "legacy", ConvertedContent: "content",
	}}}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(bytes.NewReader(raw)); err == nil {
		t.Fatal("the stored rows decode as owner input, so this test cannot tell an export from them")
	}
	if raw, err = json.Marshal(stored.ForExport()); err != nil {
		t.Fatal(err)
	}
	back, err := Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("an unchanged export is refused: %v", err)
	}
	if len(back.Profiles) != 1 || back.Profiles[0].Tier != "human" {
		t.Errorf("the export lost the profile's explicit tier: %+v", back.Profiles)
	}
	if stored.Profiles[0].ConvertedDigest != "legacy" || stored.Profiles[0].ConvertedContent != "content" {
		t.Errorf("exporting erased the stored row's provenance: %+v", stored.Profiles[0])
	}
}

// privateKindProfile is a profile of APP with a kind of its own, written as the conversion writes
// it (policyrev.EncodePrivateKind), its allow set by allow: nil is any method and path, and an
// empty list no path at all.
func privateKindProfile(t *testing.T, name string, allow []proxyrules.Allow) (policyrev.ProfileRow, proxyrules.Kind) {
	t.Helper()
	kind := proxyrules.Kind{
		Name: policyrev.PrivateKindName(name), Hosts: []string{"api.github.com"},
		Headers: []string{"authorization"}, Variables: []string{}, Ways: []string{proxyrules.WaySwap, proxyrules.WayMint},
		Allow: allow,
	}
	raw, err := policyrev.EncodePrivateKind(kind)
	if err != nil {
		t.Fatal(err)
	}
	return policyrev.ProfileRow{Name: name, Credential: "APP", GitHub: json.RawMessage(storedScope), ProxyKind: kind.Name, PrivateKind: raw}, kind
}

// canonicalProfiles is profiles as one RFC 8785 document, which is how a row is compared and
// hashed: by what it says, whatever the order of its keys and its white space.
func canonicalProfiles(t *testing.T, profiles []policyrev.ProfileRow) string {
	t.Helper()
	data, err := json.Marshal(profiles)
	if err != nil {
		t.Fatal(err)
	}
	value := jsontext.Value(data)
	if err := value.Canonicalize(); err != nil {
		t.Fatal(err)
	}
	return string(value)
}

// TestAnExportedPrivateKindReadsBackAsItsRow: a profile's own kind is exported inline, and the
// export sent back as a proposal reads as the same row, every rule of the kind kept, an allow of
// any path apart from an allow of none. Its control is the same comparison of the two allows'
// rows against each other, which must differ: a reader that read both as one would pass the
// round trip of each and fail there.
func TestAnExportedPrivateKindReadsBackAsItsRow(t *testing.T) {
	anyPath, anyKind := privateKindProfile(t, "APP_ANY_PATH", nil)
	noPath, noKind := privateKindProfile(t, "APP_NO_PATH", []proxyrules.Allow{})
	plain := policyrev.ProfileRow{Name: "APP_PLAIN", Credential: "APP", GitHub: json.RawMessage(storedScope), ProxyKind: "github"}
	stored := File{Format: Format, Profiles: []policyrev.ProfileRow{anyPath, noPath, plain}}
	raw, err := json.Marshal(stored.ForExport())
	if err != nil {
		t.Fatal(err)
	}
	back, err := Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("an export holding private kinds is refused as a proposal: %v", err)
	}
	if got, want := canonicalProfiles(t, back.Profiles), canonicalProfiles(t, stored.Profiles); got != want {
		t.Fatalf("the export read back as\n%s\nwant the rows it was exported from\n%s", got, want)
	}
	for i, want := range []proxyrules.Kind{anyKind, noKind} {
		got, err := back.Profiles[i].Kind("", nil)
		if err != nil || got == nil || !reflect.DeepEqual(*got, want) {
			t.Fatalf("%s's kind read back as %+v, %v; want %+v", back.Profiles[i].Name, got, err, want)
		}
	}
	if back.Profiles[2].PrivateKind != nil {
		t.Fatalf("a profile with no kind of its own read back with private_kind %s; want none", back.Profiles[2].PrivateKind)
	}

	collapsed, _ := privateKindProfile(t, "APP_NO_PATH", nil)
	if canonicalProfiles(t, []policyrev.ProfileRow{collapsed}) == canonicalProfiles(t, back.Profiles[1:2]) {
		t.Fatal("an allow of any path and an allow of none compare as one row; the round trip above could not tell them apart")
	}
}

// TestANullPrivateKindIsNone: a proposal that gives private_kind as the JSON value null proposes
// a profile with no kind of its own, and reads as that row exactly, with no private_kind member,
// so its digest is the digest of the row the store will hold. Its control is the plain decode of
// the same profile, which keeps the null: what the file reader drops, encoding/json alone does
// not.
func TestANullPrivateKindIsNone(t *testing.T) {
	const profile = `{"name":"APP_PLAIN","credential":"APP","github":{},"allow":null,"proxy_kind":"github","private_kind":null}`
	for name, decode := range map[string]func() (File, error){
		"a file": func() (File, error) {
			return Decode(strings.NewReader(`{"format":"cipher-policy/1","profiles":[` + profile + `]}`))
		},
		"an API submission": func() (File, error) {
			sub, err := DecodeSubmission(strings.NewReader(`{"format":"cipher-policy/1","via":"api","profiles":[` + profile + `]}`))
			return sub.File, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			file, err := decode()
			if err != nil {
				t.Fatal(err)
			}
			if len(file.Profiles) != 1 || file.Profiles[0].PrivateKind != nil {
				t.Fatalf("the profile read back as %+v; want no private kind", file.Profiles)
			}
			written, err := json.Marshal(file.Profiles[0])
			if err != nil || bytes.Contains(written, []byte(`"private_kind"`)) {
				t.Fatalf("the profile writes as %s, %v; want no private_kind member", written, err)
			}
		})
	}
	var bare policyrev.ProfileRow
	if err := json.Unmarshal([]byte(profile), &bare); err != nil || bare.PrivateKind == nil {
		t.Fatalf("the control, a plain decode of the profile, holds private_kind %q, %v; want the null kept, which is what the reader drops", bare.PrivateKind, err)
	}
}

// decodeProfile reads one profile, written as the members after its name and credential, by both
// readers of a policy file, and answers what they agree on.
func decodeProfile(t *testing.T, members string) (policyrev.ProfileRow, error) {
	t.Helper()
	profile := `"profiles":[{"name":"OTHER_READ","credential":"APP","github":` + storedScope + `},{"name":"WIDGETS_READ","credential":"APP",` + members + `}]}`
	file, err := Decode(strings.NewReader(`{"format":"cipher-policy/1",` + profile))
	sub, subErr := DecodeSubmission(strings.NewReader(`{"format":"cipher-policy/1","via":"api",` + profile))
	if (err == nil) != (subErr == nil) || err != nil && err.Error() != subErr.Error() || !reflect.DeepEqual(file, sub.File) {
		t.Fatalf("a file reads as %+v, %v and an API submission as %+v, %v; want one answer", file, err, sub.File, subErr)
	}
	if err != nil {
		return policyrev.ProfileRow{}, err
	}
	return file.Profiles[1], nil
}

// TestAProfilesNamesAreExact: a name that no column of a profile knows, one in another case and one
// written twice are refused at any depth, by path. The control is the same profile spelled right.
func TestAProfilesNamesAreExact(t *testing.T) {
	const kind = `{"name":"widgetsxread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["swap","mint"],"allow":[{"method":"GET","pathPrefix":"/repos/acme"}]}`
	const valid = `"github":` + storedScope + `,"allow":[{"method":"GET","pathPrefix":"/repos/acme"}],"proxy_kind":"widgetsxread","private_kind":` + kind
	if _, err := decodeProfile(t, valid); err != nil {
		t.Fatalf("the profile spelled right is refused: %v", err)
	}
	const named = `profiles.1 ("WIDGETS_READ"): `
	for _, row := range []struct{ right, wrong, want string }{
		{`"repositories"`, `"repository"`, named + `unknown field "repository" in github`},
		{`"repositories"`, `"Repositories"`, named + `unknown field "Repositories" in github`},
		{`"repositories"`, `"repositories":[],"repositories"`, `field "repositories" is written twice in profiles.1.github`},
		{`"permissions"`, `"permission"`, named + `unknown field "permission" in github`},
		{`"metadata"`, `"metadata":"write","metadata"`, `field "metadata" is written twice in profiles.1.github.permissions`},
		{`"allow":[{"method":"GET","pathPrefix"`, `"allow":[{"method":"GET","path_prefix"`, named + `unknown field "path_prefix" in allow.0`},
		{`"allow":[{"method":"GET","pathPrefix"`, `"allow":[{"method":"GET","pathprefix"`, named + `unknown field "pathprefix" in allow.0`},
		{`"allow":[{"method":"GET"`, `"allow":[{"method":"POST","method":"GET"`, `field "method" is written twice in profiles.1.allow.0`},
		{`"hosts"`, `"host"`, named + `unknown field "host" in private_kind`},
		{`"hosts"`, `"Hosts"`, named + `unknown field "Hosts" in private_kind`},
		{`"hosts"`, `"hosts":[],"hosts"`, `field "hosts" is written twice in profiles.1.private_kind`},
		{`"mint"],"allow":[{"method":"GET","pathPrefix"`, `"mint"],"allow":[{"method":"GET","path"`, named + `unknown field "path" in private_kind.allow.0`},
	} {
		t.Run(row.wrong, func(t *testing.T) {
			wrong := strings.Replace(valid, row.right, row.wrong, 1)
			if wrong == valid {
				t.Fatalf("the profile does not hold %s", row.right)
			}
			if _, err := decodeProfile(t, wrong); err == nil || !strings.HasSuffix(err.Error(), row.want) {
				t.Errorf("the profile answers %v; want a refusal ending %s", err, row.want)
			}
		})
	}
}

// TestADefaultLeftOutAndOneWrittenAreOneRow: a scope that leaves out its value reads as the row that
// writes the default, so the two hash alike and a change from one to the other changes nothing. Its
// control is a scope of another value, which is another row.
func TestADefaultLeftOutAndOneWrittenAreOneRow(t *testing.T) {
	scope := func(value string) string {
		return `"github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read"}` + value + `}`
	}
	rows := map[string]string{}
	for name, members := range map[string]string{
		"left out": scope(""), "written": scope(`,"value":"installations"`), "another": scope(`,"value":"token"`),
		"with an allow of null": scope("") + `,"allow":null`,
	} {
		row, err := decodeProfile(t, members)
		if err != nil {
			t.Fatal(err)
		}
		rows[name] = canonicalProfiles(t, []policyrev.ProfileRow{row})
	}
	if rows["left out"] != rows["written"] || rows["with an allow of null"] != rows["written"] {
		t.Errorf("one scope reads as three rows:\n%s\n%s\n%s", rows["left out"], rows["with an allow of null"], rows["written"])
	}
	if rows["another"] == rows["written"] {
		t.Error("a scope of another value reads as the same row, so the comparison above could not fail")
	}
}

// TestAMisspelledLimitWouldReachEveryRepository shows the harm the refusal prevents. A profile that
// spells repositories as repository is refused. Read as the columns were read before that check, it
// holds no list, and the token GitHub mints of it reads a repository its author never named. The same
// profile spelled right mints a token that reads the one it names and not the other.
func TestAMisspelledLimitWouldReachEveryRepository(t *testing.T) {
	misspelled := strings.Replace(storedScope, `"repositories"`, `"repository"`, 1)
	if row, err := decodeProfile(t, `"github":`+misspelled); err == nil {
		t.Errorf("a profile that misspells repositories was read as %s", row.GitHub)
	}
	right, err := decodeProfile(t, `"github":`+storedScope)
	if err != nil {
		t.Fatal(err)
	}
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 7}}).Answer)
	reads := func(scope json.RawMessage, repository string) bool {
		t.Helper()
		var block policy.GitHubBlock
		if err := json.Unmarshal(scope, &block); err != nil {
			t.Fatal(err)
		}
		minted, err := secrets.GitHubApp{Base: github.URL()}.Mint(t.Context(), secrets.MintRequest{
			Name: "WIDGETS_READ", Source: "APP", Type: policy.TypeGitHubApp, Value: policytest.TypeValue(policy.TypeGitHubApp),
			GitHub: &secrets.GitHubScope{Accounts: block.Accounts, Repositories: block.Repositories, Permissions: block.Permissions, Value: block.Value},
		})
		if err != nil {
			t.Fatalf("mint a token of %s: %v", scope, err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, github.URL()+"/repos/"+repository, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+minted.Value)
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = answer.Body.Close()
		if answer.StatusCode != http.StatusOK && answer.StatusCode != http.StatusNotFound {
			t.Fatalf("the stand-in answers the read of %s %d; want 200 or 404", repository, answer.StatusCode)
		}
		return answer.StatusCode == http.StatusOK
	}
	if !reads(right.GitHub, "acme/widgets") || reads(right.GitHub, "acme/gadgets") {
		t.Error("the profile spelled right does not read acme/widgets alone, so the case below shows nothing")
	}
	if !reads(json.RawMessage(misspelled), "acme/gadgets") {
		t.Error("the misspelled profile, read without the check, does not reach acme/gadgets; the harm this test names is not there")
	}
}
