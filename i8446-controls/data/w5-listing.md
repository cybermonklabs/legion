# W5's rule-4 listing: scope and group rulings

`tools/w5edges` lists the rule-4 candidates of the notes this change edits, `envoy` and `envoy-listener`, in their production Go files and, by ruling 75eb7d47 (dispatch://INFRA-8446/comment/75eb7d47-b98d-461d-a4e2-47141a012972), their production shell, jq and Python scripts: a `.sh`, `.bash`, `.jq` or `.py` file, or one with no extension whose first line is a `sh`, `bash` or `python` `#!` line, and whose name does not mark a test (`.test.`, `_test`, a `test-` or `test_` prefix, or a `test` or `tests` directory).
A script's whole text is read by the four kinds of 111fec30 (identifier, path, env, route).

The constant kind (ruling 6c581611, dispatch://INFRA-8446/comment/6c581611-083d-4698-b49d-bf4efa6c3f97) matches a Go string constant of another component's production code (`Name [Type] = "value"` or `Name = Type("value")`, one name, a nonempty value) by each upper-case token of a comment, string or script, and by the whole value of a string or quoted script string when that value is a name: an upper-case token, or a value with no space that holds a letter and one of `_ . : / -`.
Decision e550c951 (dispatch://INFRA-8446/comment/e550c951-9576-4c83-95cb-c22abc5084e7) keeps that filter: rule 4 concerns names and formats, and a common word defines no component's format.

Counts at `8815c5153c68` against the merge base `46ca9037265a`:

| constant kind | listed | parent | descendant | missing | unjudged missing or descendant rows | their values |
| --- | --- | --- | --- | --- | --- | --- |
| every whole value | 15,148 | 966 | 2,731 | 4,992 | 7,595 (182 of them hold a tab or a newline) | 409 |
| names only | 3,097 | 197 | 232 | 303 | 535 | 65 |

Group ruling of e550c951: an environment variable that the operating system, the shell or a standard tool defines (`PATH`, `TMPDIR`, `HOME`, `USER`, `SHELL`, `PWD`, `LANG`, `TERM`, `GOPATH`, `GOFLAGS`, `CGO_ENABLED` and the like) is no component's format, so each of its rows is judged no edge, basis `outside`, citing that decision.

`w5-ruled-edges.tsv` holds the edges a ruling adds that no listed row carries: `envoy` -> `daemon-workflow` is a regular expression in a jq script (75eb7d47 point 2, e550c951 point 3), which no kind matches.
