D = "/legion/scratch/tmp/wr/m/packages/envoy/internal/dispatch/docs/"
def edit(path, pairs):
    s = open(path).read()
    for a, b in pairs:
        assert s.count(a) == 1, (path, s.count(a), a); s = s.replace(a, b)
    open(path, "w").write(s)
edit(D + "guarded_markers.go", [("""func applyGuardedUpdates(doc *crdt.Doc, judge *roomRendering, updates [][]byte) error {
	if judge == nil {
		judge = &roomRendering{}
	}
	defer judge.messages.partsToCome.Store(false)
	for index, update := range updates {
		judge.messages.partsToCome.Store(index < len(updates)-1)
		if err := doc.ApplyGuardedUpdateV1(update); err != nil {
			return err
		}
	}
	return nil
}
""", """var guardedRestore = originOfAGuardedRestore()

func originOfAGuardedRestore() (origin any) {
	doc := crdt.New()
	defer doc.Destroy()
	doc.OnAfterTransaction(func(txn *crdt.Transaction) { origin = txn.Origin })
	if err := doc.ApplyGuardedUpdateV1(emptyUpdateV1); err != nil {
		panic(err)
	}
	return origin
}

func applyGuardedUpdates(doc *crdt.Doc, updates [][]byte) (err error) {
	restore := func() {
		for err == nil && len(updates) > 0 {
			update := updates[0]
			updates = updates[1:]
			if refused := doc.ApplyGuardedUpdateV1(update); refused != nil {
				err = refused
			}
		}
	}
	inObserver := false
	defer doc.OnAfterTransaction(func(txn *crdt.Transaction) {
		if txn.Origin == guardedRestore && !inObserver {
			inObserver = true
			restore()
		}
	})()
	restore()
	return err
}
""")])
edit(D + "waiting_messages.go", [('	"sync"\n	"sync/atomic"\n', '	"sync"\n'), ("	freed       bool\n	partsToCome atomic.Bool\n}\n", "	freed       bool\n}\n")])
edit(D + "page_update_check.go", [
("""func (r *roomRendering) holdUntilRestored(check func(any, *crdt.ApplyView) error) func(any, *crdt.ApplyView) error {
	return func(origin any, view *crdt.ApplyView) error {
		if r.messages.partsToCome.Load() && isGuardedLanding(origin) && !view.Drained() {
			return &crdt.HeldMessagesError{}
		}
		return check(origin, view)
	}
}

""", ""),
("""	doc.SetApplyCheck(judge.holdUntilRestored(s.refuseWholeMessage(room, judge, refusedSuffixCheck(judge,
		landedRootsCheck(doc, pageUpdateCheck(insertedMembershipCheck(fragment, holds, &s.serviceSeams, judge), judge))))))
""", """	doc.SetApplyCheck(s.refuseWholeMessage(room, judge, refusedSuffixCheck(judge,
		landedRootsCheck(doc, pageUpdateCheck(insertedMembershipCheck(fragment, holds, &s.serviceSeams, judge), judge)))))
"""),
("	doc.SetApplyCheck(text.holdUntilRestored(landedRootsCheck(doc, pageUpdateCheck(insertedMembershipCheck(fragment, holds, nil, text), text))))\n",
 "	doc.SetApplyCheck(landedRootsCheck(doc, pageUpdateCheck(insertedMembershipCheck(fragment, holds, nil, text), text)))\n"),
("	return applyGuardedUpdates(doc, text, guarded.updates)\n", "	return applyGuardedUpdates(doc, guarded.updates)\n"),
("	rendering := s.renderingOf(live)\n	if rendering != nil {\n		rendering.awaitMessages(guarded.messages)\n", "	if rendering := s.renderingOf(live); rendering != nil {\n		rendering.awaitMessages(guarded.messages)\n"),
("	return applyGuardedUpdates(live, rendering, guarded.updates)\n", "	return applyGuardedUpdates(live, guarded.updates)\n"),
])
edit(D + "read_behind_test.go", [("applyGuardedUpdates(live, nil, guarded.updates)", "applyGuardedUpdates(live, guarded.updates)")])
edit(D + "commit_classification_test.go", [("applyGuardedUpdates(reloaded, nil, loaded.guarded.updates)", "applyGuardedUpdates(reloaded, loaded.guarded.updates)")])
edit("/legion/scratch/tmp/wr/m/packages/envoy/ARCHITECTURE.md", [("  None of them lands before the last one is restored, so edits that wait together are judged together.\n",
 "  None of them lands before the last one is restored, so edits that wait together are judged together, and only once (`applyGuardedUpdates`).\n")])
