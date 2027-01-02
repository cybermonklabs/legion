import os, sys
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from carry import *
k, t = D + 'api/apitest/testserver/kept_blocks_switch.go', D + 'api/tests/conversations/text_codec_test.go'
def checks(at):
    return {k: sub(show(at, k), [
 ('items := []struct{ kind, id string }{{"comment", comment}, {"message", message}, {"ask", question}}', 'items := []struct{ kind, id string }{{"comment", comment}, {"comment", message}, {"ask", question}}'),
 ("`delete from ` + item.kind + `_blocks where ` + item.kind + `_id = $1 and block_id = 'b3'`", "`delete from comment_blocks where comment_id = $1 and block_id = 'b3'`"),
 ("`update ` + item.kind + `_blocks set type = 'text', text_sha256 = $2 where ` + item.kind + `_id = $1 and block_id = 'b1'`", "`update comment_blocks set type = 'text', text_sha256 = $2 where comment_id = $1 and block_id = 'b1'`"),
 ("`update ` + item.kind + `_blocks set type = 'text', text_sha256 = $2 where ` + item.kind + `_id = $1 and block_id = 'b2'`", "`update comment_blocks set type = 'text', text_sha256 = $2 where comment_id = $1 and block_id = 'b2'`"),
 ('index the %s again = %v (%v), want it done", step.name, item.kind, done, err)', 'index the %s %s again = %v (%v), want it done", step.name, item.kind, item.id, done, err)'),
 ])}
def references(at):
    s = show(at, t).decode()
    a, b = 'write.send("What holds "+cited+" up?")', 'write.send("What holds " + cited + " up?")'
    assert s.count(a) == 1 and s.count(b) == 1
    s = s.replace(a, 'write.send(body)').replace(b, 'write.send(body)')
    s = s.replace('\t\ttexts, references := stored()\n', '\t\tbody := "What holds " + cited + " up for " + write.name + "?"\n\t\ttexts, references := stored()\n')
    return {t: s.encode()}
def names(at):
    s = show(at, t).decode()
    p = s.index('func TestEachReadThatNamesItems'); h, s = s[:p], s[p:]
    def r(a, b, n=1):
        nonlocal s
        assert s.count(a) == n, (s.count(a), a); s = s.replace(a, b)
    r('\tconst limit = 240\n', '')
    r('\t\tproject, name, ellipsis string\n', '\t\tproject, name, ellipsis string\n\t\tlimit                   int\n')
    r('{"EDGES", "the edges into an issue", "", ', '{"EDGES", "the edges into an issue", "", 480, ')
    for q, n in (('CLOSED', 'the references of an issue'), ('SUMMED', "the summary of an issue's references"), ('CITED', 'the references of a document'), ('AIMED', 'the targets of references')):
        r('{"%s", "%s", "", ' % (q, n), '{"%s", "%s", "", 240, ' % (q, n))
    r('{"PERSON", "the page of a person", "…", ', '{"PERSON", "the page of a person", "…", 240, ')
    r('strings.Repeat("x", limit-len(', 'strings.Repeat("x", read.limit-len(')
    return {t: (h + s).encode()}
carry({
 'checks': (checks, 'dispatch: the cutover case reads a message where it is stored\n\nA message to an agent is a row of comments, and so are its blocks.'),
 'references': (references, 'dispatch: each write of the test sends a text of its own\n\nThe answer about one text is kept, so the question with the words of the\ncomment asked nothing.'),
 'names': (names, 'dispatch: an edge from a part of a comment shows the longer cut\n\nIts text is the text of the block, which is cut at 480 characters.'),
})
