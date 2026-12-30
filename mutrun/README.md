# 79 breaks of pmdoc/attrs.go that no test of pmdoc notices

`pmdoc79.txt` lists each break: the function, its line at 4af1337cee5, the kind, the code before and after.
Two kinds: 43 change a default value or the flag that leaves a default out, and 36 drop or rename one of twelve fields of the mark `proofSuggestion`.

`main.go` makes each break in a copy of the code and runs tests on it. `pmdoc79.json` is its setting:

- the old tests, at 4af1337cee5: `TestEveryCoreNodeAndMarkAttributeTheEditorDeclaresIsTyped` and two more that the same pull request deleted
- today's tests: the whole package `pmdoc`, without the 23 timed and counted tests that its BUILD.bazel keeps out of `pmdoc_test`

To run it on another commit, copy this folder into that commit's root, and from there:

    git worktree add ../base 4af1337cee50e77ded09bae575b714e95b777fb5
    (cd mutrun && GOWORK=off go build -o /tmp/mutrun .)
    /tmp/mutrun "$PWD/../base" "$PWD" mutrun/pmdoc79.json /tmp/pmdoc79.result.json

The output has one line `LOST` for each break that the old tests catch and today's miss, and a line `counts:`.
A test that closes the gap leaves no `LOST` line. First check that both lines `unbroken` say `passes`.
The tool finds the same code in today's `attrs.go` by its text. It lists a break that it cannot place there under `in changed functions, with no counterpart today`, and does not test it.
