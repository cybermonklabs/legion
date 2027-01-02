import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
O='alignment_oracle_test.go'; G='alignment_generated_test.go'
ed(O,('alignCostTree(recordedWithoutIDs(t, row.live), nil)','alignCostTree(t, recordedWithoutIDs(t, row.live), nil)'),
('	live = alignCostTree(live, nil)\n','	live = alignCostTree(t, live, nil)\n'))
ed(G,('''		case isList(node):
			setSpreadAsRead''','''		case node.Type == "heading":
			core := attrsOf[HeadingAttrs](node.Attrs.Core)
			core.ID = Some("")
			node.Attrs.Core = core
			node.SetID("")
		case isList(node):
			setSpreadAsRead'''))
# capped20000
F='alignment_capped20000_test.go'
ed(F,('''		drawn := g.cappedDocument()
		live, err := Parse(drawn)
		if err != nil {
			t.Fatalf("seed %d: parse capped document: %v\\n%s", seed, err, drawn)
		}
		g.decorate(live)
''','''		live := g.cappedDocument()
		EnsureBlockIDs(live)
		g.decorate(live)
'''),
('''		liveText, err := Render(live)
		if err != nil {
			t.Fatalf("seed %d: render live document: %v", seed, err)
		}
		upload, err := Render(edited)
		if err != nil {
			t.Fatalf("seed %d: render capped edits %v: %v", seed, edits, err)
		}
		next, err := parseUnstamped(upload, NewWriteBudget())
		if err != nil {
			t.Fatalf("seed %d: parse capped upload: %v\\n%s", seed, err, upload)
		}
		ref := newAlignRef(StripAnchorMarks(live), next, writtenBlockIDs(next))
''','''		upload := uploadedBlocks(edited)
		ref := newAlignRef(StripAnchorMarks(live), upload, writtenBlockIDs(upload))
'''),
('exclusions["render changed the generated block shape"]++','exclusions["the upload changed the generated block shape"]++'),
('capped20000Judge(t, liveText, upload, live, alignBudget)','capped20000Judge(t, upload, live, alignBudget)'),
('capped20000Judge(t, liveText, upload, live, 0)','capped20000Judge(t, upload, live, 0)'),
('%s\\nlive markdown:\\n%s\\nuploaded markdown:\\n%s", seed, edits, failure, liveText, upload)','%s\\nlive blocks:\\n%s\\nuploaded blocks:\\n%s", seed, edits, failure, described(live), described(upload))'),
('''func capped20000Judge(t *testing.T, liveText, upload string, live *Node, budget int) (string, bool, *alignedUpload) {
	t.Helper()
	next, err := parseUnstamped(upload, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse upload at budget %d: %v", budget, err)
	}
	compared''','''func capped20000Judge(t *testing.T, next, live *Node, budget int) (string, bool, *alignedUpload) {
	t.Helper()
	liveWritten := uploadedBlocks(live)
	compared'''),
('oracleStands(liveText, upload, stands, asked, exempt)','oracleStands(liveWritten, next, stands, asked, exempt)'),
('''	var parsed *Node
	var parsedStands map[*Node]*Node
	if budget == alignBudget {
		result, aligned, _, parseErr := ParseWritten(upload, live)
		err = parseErr
		if err == nil {
			parsed = asUploadedCopy(result)
			parsedStands, err = aligned.In(live, parsed)
		}
	} else {
		parsed, err = parseUnstamped(upload, NewWriteBudget())
		if err == nil {
			var aligned *StandIns
			aligned, err = carryBlockIDsWithin(parsed, live, writtenBlockIDs(parsed), budget)
			if err == nil {
				EnsureBlockIDs(parsed)
				parsedStands, err = aligned.In(live, parsed)
			}
		}
	}
	if err != nil {
''','''	uploaded := cloneNode(next)
	aligned := matched(t, uploaded, live, budget)
	EnsureBlockIDs(uploaded)
	if budget == alignBudget {
		uploaded = asUploadedCopy(uploaded)
	}
	uploadedStands, err := aligned.In(live, uploaded)
	if err != nil {
'''),
('blockPaths(live), blockPaths(parsed)\n','blockPaths(live), blockPaths(uploaded)\n'),
('range parsedStands {','range uploadedStands {'),
('"budget %d parse stand-ins %v','"budget %d match\'s stand-ins %v'),
('capped20000OracleIDs(liveText, upload, carried, alignment)\n	if','capped20000OracleIDs(liveWritten, next, carried, alignment)\n	if'),
('''func capped20000OracleIDs(liveText, upload string, carried map[string]string, alignment *alignedUpload) (string, bool) {
	return oracleIDs(liveText, upload, carried, alignment)
''','''func capped20000OracleIDs(live, upload *Node, carried map[string]string, alignment *alignedUpload) (string, bool) {
	return oracleIDs(live, upload, carried, alignment)
'''),
)
# id contract
F='alignment_id_contract_test.go'
ed(F,('func oracleIDInput(liveText, uploadText string, live, next *Node) (*readingIDChoiceInput, bool) {\n	liveTree, nextTree, sets, fits := oracleReadTexts(liveText, uploadText)\n',
'func oracleIDInput(liveWritten, upload, live, next *Node) (*readingIDChoiceInput, bool) {\n	liveTree, nextTree, sets, fits := oracleReadTrees(liveWritten, upload)\n'),
('live: "A\\n\\nS\\n\\nS\\n", upload: "S\\n\\nS\\n\\nA\\n"}','live: recordedWithoutIDs(t, "A\\n\\nS\\n\\nS\\n"), upload: recordedWithoutIDs(t, "S\\n\\nS\\n\\nA\\n")}'),
('live: "x\\n\\nx\\n\\nEnd.\\n\\n***\\n\\n***\\n", upload: "x\\n\\ny\\n\\nx\\n\\nx\\n\\nEnd.\\n\\n***\\n"}','live: recordedWithoutIDs(t, "x\\n\\nx\\n\\nEnd.\\n\\n***\\n\\n***\\n"), upload: recordedWithoutIDs(t, "x\\n\\ny\\n\\nx\\n\\nx\\n\\nEnd.\\n\\n***\\n")}'),
)
s=open(P+F).read(); a=s.index('			g := &alignGen{rng: rand.New(rand.NewPCG(seed, 7439))'); b=s.index('		})\n	}\n}\n',a)
s=s[:a]+'''			draw := alignGenDrawLive(t, seed, alignGenCaps)
			check := alignGenCheck{t: t, seed: seed, live: draw.live, liveWritten: draw.written, tally: map[string]int{}}
			check.upload(draw.written, nil, draw.live, alignGenOrigins(draw.live, draw.live))
			edited, origins, edits, upload := draw.edit()
			check.upload(upload, edits, edited, origins)
'''+s[b:]; open(P+F,'w').write(s)
unimp(F,'math/rand/v2')
# readings id choice
F='reading_id_choice_test.go'
s=open(P+F).read()
a=s.index('func TestWholeStrictReadingIDChoiceTieFixtures('); b=s.index('		t.Run(test.name',a)
seg=re.sub(r'live: ("(?:[^"\\]|\\.)*"), upload: ("(?:[^"\\]|\\.)*"),',r'live: recordedWithoutIDs(t, \1), upload: recordedWithoutIDs(t, \2),',s[a:b])
print(seg.count('recordedWithoutIDs'))
s=s[:a]+seg+s[b:]; open(P+F,'w').write(s)
ed(F,('	name, live, upload string\n	outside            []string\n	decorate           func(live, next []*Node)\n	want               map[string]string\n	adjacencyControl   bool\n	leastControl       bool\n',
'	name             string\n	live, upload     *Node\n	outside          []string\n	decorate         func(live, next []*Node)\n	want             map[string]string\n	adjacencyControl bool\n	leastControl     bool\n'),
('''	live, err := Parse(test.live)
	if err != nil {
		t.Fatalf("parse live fixture: %v\\nlive: %q", err, test.live)
	}
	livePaths''','''	live, next := cloneNode(test.live), cloneNode(test.upload)
	EnsureBlockIDs(live)
	livePaths'''),
('''	if strings.Contains(test.upload, "<<id ") {
		return nil, "typed blocks outside the oracle domain"
	}
	next, err := parseUnstamped(test.upload, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse uploaded fixture: %v\\nupload: %q", err, test.upload)
	}
''',''),
('oracleReadTexts(test.live, test.upload)','oracleReadTrees(test.live, test.upload)'),
('the parsed tree has no oracle block','the tree has no oracle block'),
('the oracle has %d blocks, the parsed tree %d','the oracle has %d blocks, the tree %d'),
('name: "ids/" + group.name + "/" + row.name, live: row.live, upload: row.upload}','name: "ids/" + group.name + "/" + row.name, live: recordedWithoutIDs(t, row.live), upload: recordedWithoutIDs(t, row.upload)}'),
('name: "alignment stand-ins/" + row.name, live: row.live, upload: row.upload}','name: "alignment stand-ins/" + row.name, live: recordedWithoutIDs(t, row.live), upload: recordedWithoutIDs(t, row.upload)}'),
('name: "decided stand-ins/" + row.name, live: row.live, upload: row.upload, outside','name: "decided stand-ins/" + row.name, live: recordedWithoutIDs(t, row.live), upload: recordedWithoutIDs(t, row.upload), outside'),
('outside oracleReadTexts"]','outside oracleReadTrees"]'),
('		live, upload, shaped := oracleDrawnPair(random)\n		if !shaped {\n			counts["draw rejected by render/parse shape guard"]++','		live, upload, writable := oracleDrawnPair(random)\n		if !writable {\n			counts["draw that no Markdown writes or that its edits leave as it was"]++'),
)
