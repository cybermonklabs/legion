# Test data of the broker's command

## `approvals-entries.json`

The file `approvals_test.go`'s `TestApprovalsCountPrintsDecisionsAndWaitsBySecretAndClass` hands
the built `envoy-broker approvals count`: real grant-log entries in Cloud Logging's envelope,
scrubbed as `internal/cipher/approvalload/testdata/README.md` says, with one mapping over the whole
file.

Its entries, in the file's order:

1. Elements 2274 and 2284 of the private week export of 2026-11-24 to 2026-11-30
   (`internal/cipher/approvalload/testdata/README.md` names the command that reads it): a wait of
   two names and the person's grant of it.
2. A derived line, no capture: a copy of element 2274 a minute later, under another request id,
   whose `jsonPayload.message` is `broker: answered the github_app field of an earlier
   agent-secrets` (`requests.GitHubAppFieldAnsweredMessage`), not `broker: grant log`. A count that
   read every message would count it as a fifth wait.
3. Elements 15068, 15069, 15091, 15086 and 15099 of the week: a session's wait, the person's grant
   of it, the session's next wait, the session's own revoke of the first grant, and the person's
   grant of the second wait. The export holds the revoke before the second wait; this file holds it
   after, so a count that kept the file's order would read the second wait beside a grant the
   revoke has not yet ended, where the timestamps put it after the session's own revoke.
4. Element 7499 of the week: a `broker: released a grant` line.
5. The `request.created` and `request.expired` lines of
   `internal/cipher/approvalload/testdata/new-created-and-expired.json`, captured from the branch's
   dev broker: a wait whose `request.created` line records its scope, `target` `""` and
   `github_narrowing` `null`.

It was made by taking those elements of the week, in that order, and the two dev-broker lines into
one array, scrubbing it, and adding the derived line. `$d` is the directory the week's read writes
`week.json` into, and `$capture` the directory the dev broker's capture writes its two lines into,
both as `internal/cipher/approvalload/testdata/README.md` makes them; the scrubbed copy of those
two lines is that package's `testdata/new-created-and-expired.json`:

```sh
jq '[.[2274], .[2284], .[15068], .[15069], .[15091], .[15086], .[15099], .[7499]]' "$d/week.json" >week.json
jq -s '.[0] + .[1]' week.json "$capture/new-created-and-expired.json" >combined.json
# combined.json scrubbed to scrubbed.json, then:
jq '(.[0] | .insertId = "insert-derived" | .timestamp = "2026-11-24T23:23:13.345911627Z"
    | .jsonPayload.message = "broker: answered the github_app field of an earlier agent-secrets"
    | .jsonPayload.request_id = "00000000-0000-4000-8000-999999999999"
    | .jsonPayload.time = .timestamp) as $derived
  | .[0:2] + [$derived] + .[2:]' scrubbed.json >approvals-entries.json
```
