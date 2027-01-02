"""typing.py <root>: the page of the timed rig types a letter each 150 ms, and only its situation is timed."""
import sys
p = sys.argv[1].rstrip("/") + "/packages/envoy/internal/dispatch/api/tests/documents/"
def swap(name, old, new):
    s = open(p + name).read()
    assert s.count(old) == 1, (name, old, s.count(old))
    open(p + name, "w").write(s.replace(old, new))
swap("edit_time_rig_hooks_test.go", """	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatalf("wait for the page's end: %v", err)
	}
	return true
""", """	left := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(left) }()
	text := textsOf(peer.Doc.GetXmlFragment("prosemirror"))[0]
	typing, typed := time.NewTicker(150*time.Millisecond), 0
	for {
		select {
		case <-left:
			if record, err := os.OpenFile("/work/out/typed.txt", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				fmt.Fprintf(record, "TYPED %d letters in %s\\n", typed, page.Document)
				record.Close()
			}
			return true
		case <-typing.C:
			if _, err := peer.Send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "t", nil) }); err != nil {
				t.Fatalf("type a letter: %v", err)
			}
			typed++
		}
	}
""")
swap("edit_time_measure_hooks_test.go", "situations := []string{situationNone, situationPage, situationWrite}", "situations := []string{situationPage}")
swap("edit_time_measure_hooks_test.go", "			situations = append(situations, situationSilent, situationReused)\n", "")
