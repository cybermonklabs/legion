def rep(f,pairs):
    s=open(f).read()
    for a,b,n in pairs:
        assert s.count(a)==n,(f,s.count(a),a[:90]); s=s.replace(a,b)
    open(f,'w').write(s)
rep('docs/closed_version_blocks_test.go',[('ids, texts := heldParagraphs(stored, blocks)\n\t\t\tif mode == "rows"','ids, texts := heldParagraphs(markdown, blocks)\n\t\t\tif mode == "rows"',1)])
rep('docs/storedorder_reference_test.go',[('\t\t\tprevious = renderStoredFold(doc)\n','\t\t\tif previous, err = renderStoredFold(ctx, doctext.Go(), doc); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n',1),('\t\t\tcurrent = renderStoredFold(doc)\n','\t\t\tif current, err = renderStoredFold(ctx, doctext.Go(), doc); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n',1),('\t"github.com/reearth/ygo/crdt"\n)','\t"github.com/reearth/ygo/crdt"\n\n\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n)',1)])
rep('docs/version_line_feeds_test.go',[('VersionRenderingBlocks(versions.Stored{','VersionRenderingBlocks(context.Background(), doctext.Go(), "a document", versions.Stored{',4),('\t"github.com/sjawhar/envoy/internal/dispatch/model"\n','\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n\t"github.com/sjawhar/envoy/internal/dispatch/model"\n',1)])
