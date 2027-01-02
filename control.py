import sys
D=sys.argv[1]
p=D+"/itemblocks/place.go"; s=open(p).read()
open(p,"w").write(s+'''
func PlaceBySplit(body string, hashes []string) ([]Span, bool) {
	blocks := Split(body)
	if len(blocks) != len(hashes) {
		return nil, false
	}
	spans := make([]Span, len(blocks))
	for index, block := range blocks {
		if block.Hash != hashes[index] {
			return nil, false
		}
		spans[index] = Span{From: block.From, To: block.To}
	}
	return spans, true
}
''')
for f,a in (("/api/conversations/item_blocks.go","itemblocks.Place(indexedBody, hashes)"),("/refs/item_blocks.go","itemblocks.Place(body, hashes)")):
    s=open(D+f).read(); assert s.count(a)==1,f; open(D+f,"w").write(s.replace(a,a.replace("Place(","PlaceBySplit(")))
