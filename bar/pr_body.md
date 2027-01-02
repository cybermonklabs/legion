INFRA-10470, one kind of it: what a person or an agent asks the assistant in the command bar.

A question and a run each had routes of their own. They now have one address, `/api/v2/assistant-runs`, as five operations that Huma serves:

| New | Old |
| --- | --- |
| `POST /assistant-runs`, `kind: question` | `POST /going-requests` |
| `POST /assistant-runs`, `kind: run` | `POST /going-runs` |
| `GET /assistant-runs/{id}`, as JSON | `GET /going-runs/{id}` and its `/plan` |
| `GET /assistant-runs/{id}`, with `Accept: text/event-stream` | `GET /going-requests/{id}/stream`, `GET /going-runs/{id}/events` |
| `PATCH /assistant-runs/{id}`, `state: withdrawn` | `PUT /going-requests/{id}/cancellation` |
| `PATCH /assistant-runs/{id}`, `state: stopped` | `PUT /going-runs/{id}/state` |
| `PUT /assistant-runs/{id}/plan-review` | `PUT /going-runs/{id}/plan-review` |
| `PUT /assistant-runs/{id}/reversal` | `PUT /going-runs/{id}/reversal` |

The old addresses stay, and both share each step that reads or writes. No caller moves here: the page follows once this is in production.

**Who may do what**, as today:

- Each signed-in credential that names somebody asks a question, and the credential that asked it withdraws it.
- Only a person's own sign-in or personal token starts a run. Only a credential of its person with the scope `person`, bound to no project, stops it.
- Only the person in the browser approves a plan or undoes a run.

**Two changes below this kind.**

- A value of a request can now state a caller rule of its own (`AuthorityRule.Caller`) and that it belongs to the deployment (`AuthorityRule.Scope`). One `POST` takes both kinds, and a run is for a person's own credential that names no project. The gate refuses before the key of the request is claimed, and the document states both.
- A kept answer can now be a question or a run (`KeptAssistantStart`, `KeptAssistantEnd`). The stored answer says which, and the rule of that kind decides who gets a repeat, as at the old addresses.

**What the read writes.** The stream of a question stores its ending where it holds none: at its deadline, and once what its answer was made from is withdrawn. A credential that only reads goes to the runs without a look for a question.

**What differs at the new addresses:**

| Request | Old answer | New answer |
| --- | --- | --- |
| `GET` of a run by a session without the scope `person` | `403 OAUTH_SCOPE_REQUIRED` | `404 GOING_RUN_NOT_FOUND` |
| `GET` or withdrawal of a question of somebody else | `404 GOING_REQUEST_NOT_FOUND` | `404 GOING_RUN_NOT_FOUND` |
| A run that files one issue | `{"kind": "new_issue", "words": "…"}`: `201` | `{"kind": "run", "new_issue": true, "words": "…"}`: `201` |
| The stream of a question by a read-only or a delegated credential | `403 READ_ONLY_TOKEN` or `403 DELEGATION_ONLY_TOKEN` | `404 GOING_RUN_NOT_FOUND`, as for an id that nothing has |
| The same withdrawal again under its key, by who no longer sees the project of the question | `200`, with the time of the withdrawal | `200 ANSWER_NOT_KEPT`, replayed, without the words or the project |
| A run with `"mode": "never"` | `400 RUN_MODE_UNKNOWN` | `400 INVALID_INPUT` |
| A reversal under a key whose run header names a run that is not live, with a fault of its own | that fault | `404 GOING_REQUEST_NOT_FOUND` |

The answer of a question or a run has one type: `kind`, `id`, `words`, `created_at`, `question` and `run`, where the part that does not apply is `null`.

**Tests.** `assistant_runs_old_addresses_test.go` sends the requests of each captured caller to the old and the new address, compares the answers of both for a question, a run, its plan and its frames, and repeats each write under its key, also after its first answer was lost. The code compiles and `go vet` passes; none of these tests has run yet.
