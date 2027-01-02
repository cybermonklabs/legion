echo "== controls"
D=packages/envoy/internal/dispatch/docs
control() { # name file old new test [env]
  cp "$2" /tmp/held; python3 - "$2" "$3" "$4" <<'PY'
import sys
p,a,b=sys.argv[1:]; s=open(p).read(); assert s.count(a)==1,(a,s.count(a)); open(p,'w').write(s.replace(a,b))
PY
  ( cd packages/envoy; env $6 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run "$5" ) > /tmp/control.log 2>&1 && echo "CONTROL $1: PASSED, AND HAD TO FAIL" || { echo "control $1: fails as it must"; grep -a -m3 -E '^ +[a-z_]+_test.go|--- FAIL|\.go:[0-9]+:[0-9]+' /tmp/control.log | cut -c1-400; }
  cp /tmp/held "$2"
}
control "a refusal without its field" $D/editor_refusals.go 'Cells: nilIfEmpty(r.Cells), Field: r.Field}, nil
}

type editorQuoteSpansBlocks' 'Cells: nilIfEmpty(r.Cells)}, nil
}

type editorQuoteSpansBlocks' '^TestEachRefusalCrosses$' A=1
control "an answer with a field less" $D/editor_refusals.go '!reflect.DeepEqual(given, held)' 'false && !reflect.DeepEqual(given, held)' '^TestAnAnswerThatDoesNotFitIsNoAnswer$' A=1
control "a guard that is not read" $D/edit_preconditions.go 'return []string{op.Block}, nil, nil, nil' 'return nil, nil, nil, nil' '^TestTheEditorsAnswerIsTaken$' A=1
control "a count that is dropped" $D/editor_edit.go 'Grew: doctext.Counts(w.Grew),' 'Grew: doctext.Counts{},' '^TestEachEditGetsOneAnswer$' EDITS_COUNT=40
control "a wrong row" packages/proof-editor/src/edit-rules/tables.ts 'const row = rowAt(at);' 'const row = rowAt(at === 0 ? 0 : count - 1);' '^TestEachEditGetsOneAnswer$' EDITS_COUNT=40
git diff --stat -- packages/proof-editor
