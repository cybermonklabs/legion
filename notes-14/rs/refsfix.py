f='refs/version_texts_test.go'; s=open(f).read()
a=s.index("// A block's text read from a version after a schema install"); b=s.index('type storeThatClears struct')
s=s[:a]+'''// A version that the block schema of its first read refuses is read again after the install of one that
// knows its blocks.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestABlockTextReadAfterASchemaInstallAnswersTheInstalledSchemasRendering(t *testing.T) {
	const document, block = "00000000-0000-4000-8000-000000000002", ":::callout{#c1}\\nInside the callout.\\n:::"
	known := pmdoctest.CalloutKindCreatableSince(t, 1)
	unknown := known
	unknown.Types = slices.DeleteFunc(slices.Clone(known.Types), func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == "callout" })
	pmdoctest.UseBlockSchema(t, unknown)
	versionStore := storeOfOneVersion{row: storedVersionRow{number: 1, text: block + "\\n\\nA paragraph.\\n"}}
	var cache VersionTexts
	_, held, err := cache.BlockText(context.Background(), versionStore, doctext.Go(), document, 1, "c1")
	if unreadable := (*UnreadableVersionError)(nil); held || !errors.As(err, &unreadable) {
		t.Fatalf("block c1 under a schema without callouts answers held %t, error %v; want an UnreadableVersionError", held, err)
	}
	if err := pmdoc.Install(known); err != nil {
		t.Fatalf("install the schema that knows the callout: %v", err)
	}
	if got, held, err := cache.BlockText(context.Background(), versionStore, doctext.Go(), document, 1, "c1"); err != nil || !held || got != block {
		t.Errorf("block c1 after the install answers %q, held %t, error %v; want %q", got, held, err, block)
	}
}

'''+s[b:]
open(f,'w').write(s)
f='refs/block_batch_store_test.go'; s=open(f).read()
o='	return part{id, typ, "Block " + id + " cites dispatch://" + target + "."}\n'; assert s.count(o)==1
s=s.replace(o,'''	words := "Block " + id + " cites dispatch://" + target + "."
	if typ != "paragraph" {
		words = ":::" + typ + "{#" + id + "}\\n" + words + "\\n:::"
	}
	return part{id, typ, words}
''')
open(f,'w').write(s)
f='docs/window_source_test.go'; s=open(f).read(); i=s.index('a stored text in a spelling that this renderer does not write'); print(s[i-200:i+700])
