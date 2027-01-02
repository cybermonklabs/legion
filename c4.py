from carry import *
bt, tt = D + 'refs/blocks_test.go', D + 'api/tests/conversations/text_codec_test.go'
def checks(at):
    s = show(at, bt).decode()
    i = s.index('func TestATextThatNoIndexReadIsOwedItsBlocks('); h, s = s[:i], s[i:]
    a = 'IndexItem(ctx, tx, ItemComment, comment, "Keep."'; assert s.count(a) == 1
    return {bt: (h + s.replace(a, 'IndexItem(ctx, tx, nil, ItemComment, comment, "Keep."')).encode()}
def references(at):
    s = show(at, tt).decode()
    i = s.index('func TestABareReferenceStandsInCodeWhereTheCodecSaysSo('); j = s.index('\nfunc ', i + 10) if '\nfunc ' in s[i+10:] else len(s)
    h, m, e = s[:i], s[i:j], s[j:]
    return {tt: (h + sub(m.encode(), [
 ('	stored := func() (texts, references int) {\n', '	stored := func() (texts int, references []string) {\n'),
 ("			(select count(*) from refs where from_kind in ('comment', 'ask') and to_kind = 'issue' and to_id = $1)`, cited,\n",
  "			(select coalesce(array_agg(r.from_kind || ': ' || coalesce(c.body, a.question) order by coalesce(c.created_at, a.created_at)), '{}')\n				from refs r left join comments c on c.id::text = r.from_id left join asks a on a.id::text = r.from_id\n				where r.from_kind in ('comment', 'ask') and r.to_kind = 'issue' and r.to_id = $1)`, cited,\n"),
 ('if nowTexts, nowReferences := stored(); nowTexts != texts || nowReferences != references {\n			t.Errorf("%s without an answer left %d texts and %d references, want %d and %d", write.name, nowTexts, nowReferences, texts, references)',
  'if nowTexts, nowReferences := stored(); nowTexts != texts || !slices.Equal(nowReferences, references) {\n			t.Errorf("%s without an answer left %d texts and the references %q, want %d and %q", write.name, nowTexts, nowReferences, texts, references)'),
 ('		if _, now := stored(); now != references+1 {\n			t.Errorf("%s left %d references to %s, want %d", write.name, now, cited, references+1)\n',
  '		_, after := stored()\n		if len(after) != len(references)+1 {\n			t.Errorf("%s left the references %q, want one more than %q", write.name, after, references)\n'),
 ('		if _, now := stored(); now != references+1 {\n			t.Errorf("%s in code left %d references to %s, want %d as before it", write.name, now, cited, references+1)\n',
  '		if _, now := stored(); !slices.Equal(now, after) {\n			t.Errorf("%s in code left the references %q, want %q as before it", write.name, now, after)\n'),
 ]).decode() + e).encode()}
carry({'checks': (checks, 'test: the index of the test names the code that divides texts (INFRA-8402)'),
 'references': (references, 'test: the references that a write left are named (INFRA-8402)')},
 resolve={'names': {tt: lambda at: references(at)[tt]}})
