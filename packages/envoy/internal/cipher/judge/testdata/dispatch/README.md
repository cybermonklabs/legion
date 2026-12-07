# Dispatch's answers to the judge's issue reads

Each file here is one answer of the real Dispatch to a read `judge.Dispatch.Issue` makes, captured read-only and scrubbed before commit.
`dispatch_test.go` serves them from its stand-in Dispatch, so the reader is held to the shapes Dispatch sends.

| File | What it is |
| --- | --- |
| `spec-approved-by-a-person.json` | The v2 artifact list for `slug=spec` with `include=text`: a spec a person approved at its latest version, by an answered ask. |
| `plan-approved-by-its-review.json` | The same list for `slug=plan-md`: a plan its plan review (an agent's session) approved at its latest version. |
| `plan-in-draft.json` | The same list for `slug=plan-md`: a plan nobody approved, in draft. |
| `no-plan.json` | The same list for `slug=plan-md` on an issue that holds no plan: no items. |
| `asks.json` | The issue's v2 asks list (`GET /api/v2/issues/<KEY>/asks`), one page: an approval request a person answered, two an agent answered for its person (one through a personal token, one through a session), a question a person answered, and an open question. |

## The capture commands

The four document answers, one for each issue and slug, through `dispatch proxy` (the proxy's own last line goes to stderr):

```bash
d=$(mktemp -d "$TMPDIR/fx.XXXXXX") && dispatch proxy --socket "$d/s" -- sh -c 'curl -sS --unix-socket "$DISPATCH_PROXY_SOCKET" "http://dispatch/api/v2/issues/<KEY>/artifacts?slug=<slug>&include=text"' > "$d/answer.json"
```

The asks, through the same proxy:

```bash
d=$(mktemp -d "$TMPDIR/fx.XXXXXX") && dispatch proxy --socket "$d/s" -- sh -c 'curl -sS --unix-socket "$DISPATCH_PROXY_SOCKET" "http://dispatch/api/v2/issues/<KEY>/asks?limit=200&offset=0"' > "$d/asks.json"
```

`asks.json` keeps five of the captured issue's asks, chosen for the shapes above, each with every member, and its page's `total` reads five.

## The scrub

Each issue key becomes `ACME-<n>`, and its project `ACME`.
Each id becomes a fixed UUID, `00000000-0000-4000-8000-<n>`, one id to one UUID within a file.
Each login becomes `person@example.com`, and each origin field of an actor (host, machine, working directory, session title, tmux pane) the words `stand-in <field>`.
Each free text becomes neutral words: a document's markdown, an ask's question (an approval request keeps its own `Approve <document> (version <n>)?` head), an option's description, a question's own option labels other than `Done` and `Can't` (each becomes `Option <id>`), an answer's text, a block's id and answer, and a review's reason; an empty text stays empty.
A document token and a content digest become fixed hex.
Every member, its type and its nesting stay as Dispatch sent them, and so do numbers, times, states and the labels Dispatch itself writes (`Approve`, `Request changes`).
