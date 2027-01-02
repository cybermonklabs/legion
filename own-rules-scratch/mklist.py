import sys,collections
exec(open('lost.py').read().split("if __name__=='__main__'")[0])
GROUP={}
def g(name,files):
    for f in files.split(): GROUP[f]=name
g('the reader for display','display.go display_places.go display_body.go display_links.go display_json.go display_exact.go display_bounded.go')
g('the excerpt of a search hit, which the task display-search-excerpt replaces with its tests','fragment.go search_origins.go search_text.go')
g('the edits that take or write Markdown','splice.go blocks.go prepare_list.go removal.go tasks.go table_rows.go retype.go path_copy.go proven_blocks.go')
g('the reading back of a written text','readback.go readback_stored.go changed_reading.go settle_derived.go')
g('the writer','render.go render_inline.go render_table.go render_scope.go render_html_line.go render_list_spacing.go escape.go run_spellings.go run_segments.go delimiters.go marks.go mark_identity.go marks_order.go layout.go layout_splice.go layout_splicer.go layout_footnotes.go list_spacing.go line_suffix.go other_list_marker.go')
ORDER=['the reader for display','the excerpt of a search hit, which the task display-search-excerpt replaces with its tests','the edits that take or write Markdown','the reading back of a written text','the writer','the reader']
KEEPS={'operationGen.document','operationGen.fragment'}
BESIDE={}
for l in open('beside.txt'):
    l=l.strip()
    if l: a,b=l.split('\t'); BESIDE[a]=b
NOTE={}
for l in open('notes.txt'):
    l=l.rstrip('\n')
    if l: a,b=l.split('\t'); NOTE[a]=b
main=[l.rstrip('\n').split('\t') for l in open('tests.tsv')]
now=set(tests); cnt=collections.Counter(); rowsout=[]; missing=[]
REC={'recorded','recordedWithoutIDs','recordedWithIDs','requireBlocks','keepsIDsOf'}
def goesNow(n):
    by,seen=info[n]
    s=set()
    for h in seen:
        if h in KEEPS or h in('generatedOperations',): continue
        for d in test.get(h,[]):
            s|={u for u in d['uses'] or [] if u in prod and prod[u]['kind']=='func' and dest[u].startswith('goes')}
    return s
for f,n,c,goes,own,doctree in main:
    if c=='unaffected' or not goes or not (own or doctree): continue
    if n not in now: missing.append(n); continue
    gn=goesNow(n)
    if n in SPECIAL: gn=set()
    if gn:
        groups={GROUP.get(prod[u]['file'],'the reader') for u in gn}
        what='goes with the Go copy'; why='tests '+next(o for o in ORDER if o in groups)
    else:
        what='recorded' if info[n][1]&REC or any('recorded' in h for h in info[n][1]) else 'drawn as blocks'
        why=('its part on Markdown stands in '+BESIDE[n]) if n in BESIDE else ''
    if n in NOTE: why=(why+'; ' if why and not gn else '')+NOTE[n]
    cnt[what]+=1
    pk=sorted({dest[u].rstrip('?') for u in (own+' '+doctree).split() if u in dest})
    rowsout.append([f,n,what,' '.join(pk),why])
mains={r[1] for r in main}
F={d['name']:d['file'] for d in U if d['test'] and d['kind']=='func'}
for n in tests:
    if n in mains: continue
    gn=goesNow(n)
    what='goes with the Go copy' if gn else ('recorded' if any('recorded' in h for h in info[n][1]) else 'drawn as blocks')
    pk=sorted({k for k in info[n][0] if k not in('goes','new')})
    rowsout.append([F[n],n,what,' '.join(pk),('new: '+NOTE[n]) if n in NOTE else 'new'+(': the part on Markdown of a test of this list' if gn else '')]); cnt['new '+what]+=1
rowsout.sort()
for name,pk,why in [
 ('Attrs.mapStrings, MarkAttrs.mapStrings','doctree','only the settling of written strings calls them'),
 ('BlockIDRepairCount','doctree','only tests of the edits that take Markdown call it'),
 ('DocumentSize.TooHeavy','doctree','only tests that measure an uploaded Markdown text call it'),
 ('FootnoteLabelKey','doctree','only the test of a reading record calls it'),
 ('RefusalClass','doctree','only TestEachUploadOfACorpusAlignsWithinTheBudget calls it'),
 ('SchemaCreatable','doctree','only tests that read the newer element from Markdown call it'),
 ('AskWrittenContentError, typedBlockNames, EmptyDocument','doctree','only tests of the reader, the writer and the block edits call them'),
 ('parseStoredTypedAttributeValue','doctree','only TestMinutesAttributeReadsStoredCountsAndKeepsThoseAWriteLeavesUnchanged calls it'),
 ('PieceMarkdown','text','only TestAPieceReadAloneReadsAsInItsText calls it'),
]: rowsout.append(['(no test)',name,'for the task deletion: no test that stays calls this function','%s'%pk,why])
rowsout.append(['(no test)','null and absent attributes','for the task deletion: what the JSON of a document does not keep','doctree','the editor writes null for an attribute of its schema that a block does not hold, so a fixture of testdata/fixtures.json gives null where the Go reader gives no attribute: the id of html and of an image, shaped, link and linkTitle, and the attributes of a record mark. Where that differs for a text, recorded.json holds the reader\'s own blocks.'])
open('own-rules-tests.tsv','w').write('file\ttest\twhat it gets\tpackages of the declarations it calls\tnote\n'+''.join('\t'.join(r)+'\n' for r in rowsout))
print(cnt); print('missing',missing)
