import os, re, sys
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
L0, X1, F = '08f6488592ecb0448ac609c337cbc0da9497e9be', sys.argv[1], sys.argv[2]
SEAM = '94aab37d26598d662c71c41470e2f9e88e617d95'
PL, CH, RE, EX, NA = (git('rev-parse', f'origin/legion/INFRA-8402.small-texts-{b}').decode().strip() if len(sys.argv) < 4 else v for b, v in zip(
    ('places', 'checks', 'references', 'excerpts', 'names'),
    ('9d9ba19130c77f35dfcb0cf86745178ea338d835', 'dc9a2ca0af878d96c5f99ab210d0cd691cc48cb0', '44d8240d32504806b0f9a8e28d328db377c6cc30', 'b9432f1042f2b28180fff765adc5de1a5ccb7629', '3585be41b0aee84e444745b226642f08d9fa2d9a')))
BL = '053fd35fd13aabe020a398c0a491bed83d570ea1'
OA = {}
if os.path.exists(S + '/oa.files'):
    for line in open(S + '/oa.files').read().split('\n'):
        if line: OA[line] = show(open(S + '/oa.head').read().strip(), line)
dg = 'packages/envoy/checks/subject-order/depguard.yml'
def merge_rules():
    import collections
    left = collections.Counter(show(SEAM, dg).decode().split('\n'))
    row = '            - "github.com/sjawhar/envoy/internal/dispatch/doctext$"'
    added = show(F, dg).decode().split('\n').count(row) - left[row]
    assert added == 2, added
    old, new = show(SEAM, dg), show(F, dg)
    import difflib
    out = []
    a, b = old.decode().split('\n'), new.decode().split('\n')
    for op, i1, i2, j1, j2 in difflib.SequenceMatcher(None, a, b, autojunk=False).get_opcodes():
        out += [l for l in b[j1:j2] if op == 'equal' or l != row]
    return '\n'.join(out).encode()
seam_dg = merge_rules()
P1 = merge(PL, SEAM, 'Merge the newest seam of reading (INFRA-8402)', {dg: seam_dg}); print('places', P1)

dep, core, tc = D + 'api/documents/deps_documents.go', D + 'api/core/deps_documents.go', D + 'api/tests/conversations/text_codec_test.go'
comment = [("// NewDocumentsDeps gives the API the Codec that the document service reads and writes with. A test\n// that leaves input.Text nil gets the server's Go code.\n", '// NewDocumentsDeps gives the API the Codec that the document service reads and writes with, or\n// input.Text where a test gives one.\n')]
final_tc = show(F, tc).decode()
def func(name):
    i = final_tc.index(f'func {name}('); return final_tc[i:final_tc.index('\n}\n', i) + 3]
quote = func('TestAReplyFindsItsQuoteInTheReadingOfTheCodec')
def with_quote(b):
    s = b.decode(); s = s.replace('\t"sync"\n', '\t"sync"\n\t"sync/atomic"\n')
    at = s.find('func TestABareReference')
    return (s[:at] + quote + '\n' + s[at:] if at >= 0 else s.rstrip('\n') + '\n\n' + quote).encode()

def deps_of(b):
    s = b.decode()
    if 'codec = doctext.Go()' in s: s = s.replace('codec = doctext.Go()', 'codec = documents.Codec()')
    else: sys.exit('deps of checks:\n' + s)
    return sub(s.encode(), comment) if comment[0][0] in s else s.encode()
C0 = merge(CH, P1, 'Merge Places and the newest seam into the checks (INFRA-8402)', {dep: deps_of(show(CH, dep))})
C0 = merge(C0, BL, 'Merge the kept blocks into the checks (INFRA-8402)')
routes = [D + 'api/conversations/' + n for n in ('route_api_v2_agents_{session_id}_comments+post.go', 'route_api_v2_broadcasts+post.go', 'route_api_v2_comments_{id}_direct-replies+post.go', 'route_api_v2_comments_{id}_replies+post.go', 'route_api_v2_messages_{id}+patch.go', 'route_api_v2_messages_{id}_replies+post.go', 'v2_threads.go')] + [D + 'api/issues/' + n for n in ('route_api_v2_issues_{key}_notice-comments+post.go', 'route_api_v2_issues_{key}_runs_{run}_reports+put.go')]
frag = 'packages/envoy/.changes/unreleased/texts-read-by-one-reader-Changed-20270102-084500.yaml'
plain = routes + [D + 'api/apicode/documents_conditions.go', D + 'api/core/reply_blocks.go', D + 'api/core/conversationkit/reply_blocks.go', 'bazel/test-case-exceptions.tsv'] + [D + 'itemblocks/' + n for n in ('BUILD.bazel', 'bounds.go', 'decision_refusals_test.go', 'notice_bounds_test.go', 'split_test.go')]
fix = {p: patched(C0, p, L0, X1) for p in plain}
fix[D + 'refs/write_work_test.go'] = patched(C0, D + 'refs/write_work_test.go', '3585be41b0aee84e444745b226642f08d9fa2d9a', 'f7b8f4e73f9ad97c3b1b99b22131870197dfc16a')
fix[core] = re.sub(rb'\t// Texts reads the texts.*\n', b'', show(C0, core)).replace(b'Texts *doctext', b'Texts    *doctext')
th, sj = D + 'api/apitest/testserver/task_dependent_notices.go', D + 'text/testdata/cases/small-texts.json'
kb, ib, mp = D + 'api/apitest/testserver/BUILD.bazel', D + 'api/tests/documents/item_blocks_test.go', D + 'docs/moved_posts_copy_test.go'
for p in (kb, ib, mp): fix[p] = patched(C0, p, X1, F)
for p in (D + 'api/apitest/testserver/kept_blocks_switch.go', D + 'api/tests/conversations/kept_blocks_switch_test.go'): fix[p] = show(F, p)
fix[dg] = show(F, dg)
fix[th], fix[sj] = patched(C0, th, X1, F), patched(C0, sj, X1, F)
fix[tc], fix[frag] = with_quote(show(C0, tc)), show(F, frag)
fix |= {p: b for p, b in OA.items() if 'asks%2F' not in p or 'artifacts' in p}
C1 = commit(C0, fix, 'dispatch: one reading decides whether a body holds a question, and a quote is looked for in it\n\nThe check read a body twice, with and without its byte order mark, where\nevery reader now drops the mark. The quote of a reply is looked for in the\nreading of the codec. Each v2 route that reads a text lists the refusal of\na text that nothing read.\n\nA stored comment, message and question keep their blocks across the\nswitch. Their tests store the blocks that an older release made of a table\nright under a paragraph, which every reader now reads as a block of its own.'); print('checks', C1)

R0 = merge(RE, C1, 'Merge the checks into the references (INFRA-8402)', {tc: with_quote(show(RE, tc)), dep: show(C1, dep)})
asks = [D + f'api/asks/route_api_v2_asks_{{id}}_{n}.go' for n in ('instructed-rewrites+post', 'rewrite+put', 'rewrites+post')]
fix = {p: patched(R0, p, L0, X1) for p in asks}
a = D + 'usecases/asking/asks.go'
fix[a] = re.sub(rb'\t// Texts reads the words of an ask.*\n', b'', patched(R0, a, '3585be41b0aee84e444745b226642f08d9fa2d9a', 'f7b8f4e73f9ad97c3b1b99b22131870197dfc16a'))
fix |= {p: b for p, b in OA.items() if 'asks%2F' in p and 'artifacts' not in p}
R1 = commit(R0, fix, 'dispatch: the questions of an ask are read with the codec of the process, and its routes say so'); print('references', R1)

E0 = merge(EX, R1, 'Merge the references into the excerpts (INFRA-8402)', {dep: show(F, dep), core: show(F, core)})
fix = {p: patched(E0, p, L0, X1) for p in (D + 'api/inbox/me_inbox.go', D + 'api/inbox/replies.go')}
for p in (D + 'api/tests/conversations/mentions_test.go', D + 'api/inbox/bridge_conversations_testhooks.go'): fix[p] = patched(E0, p, X1, F)
h = D + 'text/mentions/heads_read_test.go'
fix[h] = patched(E0, h, '3585be41b0aee84e444745b226642f08d9fa2d9a', 'f7b8f4e73f9ad97c3b1b99b22131870197dfc16a')
s = show(E0, tc).decode(); i = s.index('func TestTheInboxCutsItsLinesWithTheCodecInOneCall('); j = s.index('\n}\n', i) + 3
s = s[:i] + func('TestTheInboxCutsItsLinesWithTheCodecInOneCall') + s[j:]
fix[tc] = s.replace('\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n', '\t"github.com/sjawhar/envoy/internal/dispatch/displaymodel"\n\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n', 1).encode()
E1 = commit(E0, fix, 'dispatch: the Inbox page cuts the lines of all its rows in one call'); print('excerpts', E1)

N0 = merge(NA, E1, 'Merge the excerpts into the names (INFRA-8402)', {dep: show(F, dep), core: show(F, core), tc: show(F, tc)})
sp = 'packages/envoy/cmd/dispatch-seed/expert_press_test.go'
g, bt = D + 'refs/graph.go', D + 'refs/block_text_reads_test.go'
N1 = commit(N0, {g: patched(N0, g, L0, X1), bt: patched(N0, bt, L0, X1), sp: patched(N0, sp, X1, F)}, 'dispatch: the names of items need no origins of their own in the tests'); print('names', N1)

ix = {'.job.sh': None}
t = tree(F, ix) if '.job.sh' in git('ls-tree', '--name-only', F).decode().split() else git('rev-parse', F + '^{tree}').decode().strip()
msg = open(S + '/storedmsg.txt').read().rstrip('\n')
S1 = git('commit-tree', t, '-p', N1, data=(msg + TR).encode()).decode().strip(); print('stored', S1)
print(git('diff', '--stat', N1, S1).decode()[-3500:])
