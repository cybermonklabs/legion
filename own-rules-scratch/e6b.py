from ed import *
ed('scattered_replace_bench_test.go',('''		markdown, err := Render(got)
		t.Errorf("merged document = %q (%v), want just the peer's edit at kept block %d in the replacement", markdown, err, editedIndex)
''','''		blocks, err := got.JSON()
		t.Errorf("merged document = %s (%v), want just the peer's edit at kept block %d in the replacement", blocks, err, editedIndex)
'''))
