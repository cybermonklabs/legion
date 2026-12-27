import json
import os
import re
from pathlib import Path
import subprocess
import sys

ROOT = Path.cwd()
OUT = Path(os.environ.get('PROOF_OUT', '/tmp/proof'))
OUT.mkdir(parents=True, exist_ok=True)
NATIVE = 'packages/envoy/listenerwire/native/'
WIRE = 'packages/envoy/listenerwire/'
CATCHUP = 'packages/envoy/internal/catchup/'
TS = 'packages/contracts/src/'
FAULTS = []

def add(name, edits, package, test, language='go'):
    FAULTS.append((name, edits, package, test, language))

serialize = '''text = append(text, ']', ',')
	text = AppendJSONString(text, a.owner)
	text = append(text, ',')
	text = strconv.AppendUint(text, a.bindingGeneration, 10)'''
add('go-context-five-elements', [(NATIVE+'context.go', serialize, "text = append(text, ']')")], './listenerwire/native', 'TestContextIDVectors')
add('go-context-generation-before-owner', [(NATIVE+'context.go', serialize, '''text = append(text, ']', ',')
	text = strconv.AppendUint(text, a.bindingGeneration, 10)
	text = append(text, ',')
	text = AppendJSONString(text, a.owner)''')], './listenerwire/native', 'TestContextIDVectors')
add('go-context-generation-as-string', [(NATIVE+'context.go', 'text = strconv.AppendUint(text, a.bindingGeneration, 10)', 'text = AppendJSONString(text, strconv.FormatUint(a.bindingGeneration, 10))')], './listenerwire/native', 'TestContextIDVectors')
add('go-context-accepts-2pow53', [(NATIVE+'context.go', 'case a.bindingGeneration > JSONSequenceMax:', 'case a.bindingGeneration > JSONSequenceMax+1:')], './listenerwire/native', 'TestContextIDVectors')
keys = 'r.keys([]string{"admission_profile", "admission_profile_version", "scope", "read_only", "approve_only", "projects", "binding_generation"}, "owner")'
add('go-token-six-key-reader', [(NATIVE+'tokenanswer.go', keys, 'r.keys([]string{"admission_profile", "admission_profile_version", "scope", "read_only", "approve_only", "projects"})')], './listenerwire/native', 'TestTokenAnswerVectors')
add('go-token-missing-generation', [(NATIVE+'tokenanswer.go', keys, 'r.keys([]string{"admission_profile", "admission_profile_version", "scope", "read_only", "approve_only", "projects"}, "owner", "binding_generation")'), (NATIVE+'tokenanswer.go', 'BindingGeneration:       r.integer("binding_generation", JSONSequenceMax),', 'BindingGeneration:       func() uint64 { if r.has("binding_generation") { return r.integer("binding_generation", JSONSequenceMax) }; return 0 }(),'), (NATIVE+'tokenanswer.go', 'if r.failed() == nil && !bytes.Equal(appendTokenAnswer(make([]byte, 0, len(data)), a), data) {', 'if r.has("binding_generation") && r.failed() == nil && !bytes.Equal(appendTokenAnswer(make([]byte, 0, len(data)), a), data) {')], './listenerwire/native', 'TestTokenAnswerVectors')
add('go-token-empty-owner', [(NATIVE+'tokenanswer.go', 'a.Owner = r.matching("owner", ValidContextOwner, "a session\'s owner")', 'a.Owner = r.matching("owner", func(v string) bool { return v == "" || ValidContextOwner(v) }, "a session\'s owner")'), (NATIVE+'tokenanswer.go', 'if r.failed() == nil && !bytes.Equal(appendTokenAnswer(make([]byte, 0, len(data)), a), data) {', 'if !(r.has("owner") && a.Owner == "") && r.failed() == nil && !bytes.Equal(appendTokenAnswer(make([]byte, 0, len(data)), a), data) {')], './listenerwire/native', 'TestTokenAnswerVectors')
add('go-token-owner-bound-63', [(NATIVE+'subjects_generated.go', 'regexp.MustCompile(`^[a-z0-9-]{1,64}$`)', 'regexp.MustCompile(`^[a-z0-9-]{1,63}$`)')], './listenerwire/native', 'TestTokenAnswerVectors')
add('go-parts-five-member-reader', [(WIRE+'catchup.go', 'if json.Unmarshal(text, &members) != nil || len(members) != 7 {', 'if json.Unmarshal(text, &members) != nil || len(members) != 5 {')], './listenerwire', 'TestEveryCatchupAuthorityPartsVectorDecodesAndEncodes')
wire = (ROOT/WIRE/'catchup.go').read_text()
start = wire.index('\tif err := native.CheckJSONText(text); err != nil {', wire.index('func DecodeCatchupAuthorityParts('))
end = wire.index('\n\treturn authority, nil', start) + len('\n\treturn authority, nil')
add('go-parts-sha-only', [(WIRE+'catchup.go', wire[start:end], '\treturn native.NewContextAuthority("projects", false, nil, "", 0), nil')], './listenerwire', 'TestEveryCatchupAuthorityPartsVectorDecodesAndEncodes')
add('go-register-hashes-empty-owner', [(CATCHUP+'context_endpoint.go', 'native.ContextID(sid, request.Authority())', 'native.ContextID(sid, native.NewContextAuthority(request.Scope, request.ReadOnly, request.Projects, "", 0))')], './internal/catchup', 'TestASuppliedAuthorityThatDoesNotHashToCtxIsRefused')
copy = '''if err := request.SetAuthority(authority); err != nil {
		return request, err
	}'''
add('go-manifest-drops-owner-generation', [(CATCHUP+'parts.go', copy, 'request.Scope, request.ReadOnly, request.Projects = authority.Scope(), authority.ReadOnly(), authority.Projects()')], './internal/catchup', 'TestARegistrationInPartsStoresItsOwnerAndGenerationInItsAuthorityParts')
decode = 'authority, err := listenerwire.DecodeCatchupAuthorityParts(sid, cid, parts)'
add('go-manifest-hashes-empty-owner', [(CATCHUP+'parts.go', '\t"context"\n', '\t"context"\n\t"bytes"\n\t"crypto/sha256"\n\t"encoding/hex"\n'), (CATCHUP+'parts.go', decode, '''sum := sha256.Sum256(bytes.Join(parts, nil))
	authority, err := listenerwire.DecodeCatchupAuthorityParts(sid, hex.EncodeToString(sum[:]), parts)
	if err == nil {
		hashed, hashErr := native.ContextID(sid, native.NewContextAuthority(authority.Scope(), authority.ReadOnly(), authority.Projects(), "", 0))
		if hashErr != nil || hashed != cid { return native.ContextAuthority{}, contextRule(native.ContextRefusalAuthorityMismatch) }
	}''')], './internal/catchup', 'TestARegistrationInPartsWhoseStagedOwnerTheContextIDDoesNotHashIsRefusedAtItsManifest')
add('go-register-missing-generation', [(WIRE+'catchup.go', 'if !present {\n\t\t\tif field.optional {', 'if !present {\n\t\t\tif name == "CatchupRegisterRequest" && field.json == "binding_generation" { continue }\n\t\t\tif field.optional {')], './internal/catchup', 'TestARegistrationWithNoBindingGenerationIsABadRequestAndStoresNothing')
equal = '''if !read {
				if _, err := s.stagedAuthority(ctx, conn, sid, cid, *manifest); err != nil {
					return listenerwire.CatchupRegisterResult{}, err
				}
			}'''
add('go-equal-registration-skips-authority', [(CATCHUP+'contexts.go', equal, '')], './internal/catchup', 'TestARegistrationInPartsEqualToTheOneInForceIsRefusedWhereItsStagedOwnerTheContextIDDoesNotHash')
ts_members = '''      projects,
      owner,
      generation,'''
add('ts-context-five-elements', [(TS+'envoy-native-context.ts', ts_members, '      projects,')], '', 'each context id is its vector', 'ts')
add('ts-context-generation-before-owner', [(TS+'envoy-native-context.ts', ts_members, '      projects,\n      generation,\n      owner,')], '', 'each context id is its vector', 'ts')
add('ts-context-generation-as-string', [(TS+'envoy-native-context.ts', ts_members, '      projects,\n      owner,\n      String(generation),')], '', 'each context id is its vector', 'ts')
add('ts-token-six-key-reader', [(TS+'envoy-native-token.ts', 'const { owner, binding_generation: generation } = fields;', 'if ("owner" in fields || "binding_generation" in fields) return undefined;\n  const { owner, binding_generation: generation } = fields;')], '', 'decodeTokenAnswer', 'ts')
add('ts-token-missing-generation', [(TS+'envoy-native-token.ts', '!isWholeNumber(generation, JSON_SEQUENCE_MAX)', '(generation !== undefined && !isWholeNumber(generation, JSON_SEQUENCE_MAX))')], '', 'decodeTokenAnswer', 'ts')
add('ts-token-empty-owner', [(TS+'envoy-native-token.ts', '(owner !== undefined && !isContextOwner(owner))', '(owner !== undefined && owner !== "" && !isContextOwner(owner))')], '', 'decodeTokenAnswer', 'ts')
add('ts-token-owner-bound-63', [(TS+'envoy-native-context.ts', 'export const ENVOY_CONTEXT_OWNER_MAX_BYTES = 64;', 'export const ENVOY_CONTEXT_OWNER_MAX_BYTES = 63;')], '', 'decodeTokenAnswer', 'ts')
add('ts-parts-five-member-reader', [(TS+'envoy-catchup-codec.ts', 'if (!Array.isArray(members) || members.length !== 7) {', 'if (!Array.isArray(members) || members.length !== 5) {')], '', "every committed authority's parts", 'ts')
ts = (ROOT/TS/'envoy-catchup-codec.ts').read_text()
start = ts.index('  let members: unknown;', ts.index('export function decodeCatchupAuthorityParts('))
end = ts.index('\n  return authority;', start) + len('\n  return authority;')
add('ts-parts-sha-only', [(TS+'envoy-catchup-codec.ts', ts[start:end], '  return { scope: "projects", read_only: false, projects: [], owner: "", binding_generation: 0 };')], '', "every committed authority's parts", 'ts')

ONLY = os.environ.get('PROOF_ONLY', '')


def command_of(name, package, test, language):
    if language == 'go':
        return ['go', 'test', '-p', '2', '-count=1', '-tags', 'natslive', '-run', '^' + test + '$', package], ROOT / 'packages/envoy'
    file = 'envoy-catchup.test.ts' if 'parts' in name else 'envoy-native-token.test.ts' if 'token' in name else 'envoy-native-context.test.ts'
    return ['bun', 'test', 'src/' + file, '-t', test], ROOT / 'packages/contracts'


def execute(command, cwd):
    return subprocess.run(command, cwd=cwd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)


selected = [f for f in FAULTS if re.search(ONLY, f[0])]
clean = {}
for name, _, package, test, language in selected:
    command, cwd = command_of(name, package, test, language)
    if tuple(command) in clean:
        continue
    run = execute(command, cwd)
    ran = '[no tests to run]' not in run.stdout and not re.search(r'^ 0 pass$', run.stdout, re.M)
    clean[tuple(command)] = run.returncode == 0 and ran
    print('CLEAN', 'pass' if clean[tuple(command)] else 'FAIL', ' '.join(command), flush=True)
    if not clean[tuple(command)]:
        print(run.stdout[-4000:], flush=True)

results = []
for name, edits, package, test, language in selected:
    originals = {path: (ROOT / path).read_bytes() for path, _, _ in edits}
    try:
        for path, old, new in edits:
            p = ROOT / path
            text = p.read_text()
            if text.count(old) != 1:
                raise RuntimeError(f'{name}: expected one edit anchor in {path}, got {text.count(old)}')
            p.write_text(text.replace(old, new, 1))
        command, cwd = command_of(name, package, test, language)
        run = execute(command, cwd)
    finally:
        for path, body in originals.items():
            (ROOT / path).write_bytes(body)
    (OUT / (name + '.log')).write_text(run.stdout)
    failed = '--- FAIL:' in run.stdout if language == 'go' else re.search(r'^\(fail\)', run.stdout, re.M) is not None
    detected = clean[tuple(command)] and run.returncode != 0 and failed and '[build failed]' not in run.stdout
    if language == 'go':
        why = [l.strip()[:420] for l in run.stdout.splitlines() if '_test.go:' in l and '/dev/shm' not in l]
    else:
        why = [l.strip()[:420] for l in run.stdout.splitlines() if l.startswith(('(fail)', 'error:'))]
    results.append({'control': name, 'exit': run.returncode, 'detected': detected, 'why': why[:3]})
    print(json.dumps(results[-1]), flush=True)
    if not detected:
        print(run.stdout[-4000:], flush=True)
(OUT / 'controls.json').write_text(json.dumps(results, indent=2) + '\n')
print('controls detected', sum(r['detected'] for r in results), 'of', len(results), flush=True)
sys.exit(0 if results and all(r['detected'] for r in results) else 1)
