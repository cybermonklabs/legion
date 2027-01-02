# ciphertoken

This package decides a caller that presents an access token the secrets broker issued (`brokertoken.go`'s package comment says how).
Its directory also holds `revocation.qnt`, the revocation model that `tests/models/manifest.json` registers as `revocation`.

Live answers are reused until the monotonic request-send time plus `min(valid_for, 6 seconds)`.
The producer emits at most six seconds.
`ValidFor` accepts the historical integer range 0…8 before clamping, so mixed broker copies, either rollout order and broker rollback work.
Missing validity, negative or fractional values and values above eight admit nobody.

## Listener project checks

A listener opts into effective project answers with `envoy_projects=current` on introspection.
Cipher serves that form only to its configured `listener` account.
The scalar request puts the option in its form; the batch request puts it in the URL query.
Without that option, the response keeps the issued `projects` form.

The opted-in answer contains `issued_projects` from the verified token and an effective `projects` list, including an explicit `[]` when the last project is removed.
`Caller.Principal()` and token-shape checks use the issued list (`Caller.NamedProjects`); authorization uses `Caller.Projects`, the effective list.
The effective list may contain only issued projects, and a missing or null effective list beside an issued list is refused.
An answer without `issued_projects` is read as the legacy form.

Dispatch never opts in: Cipher asks Dispatch for the effective list before it answers, so a token check in Dispatch would wait for Dispatch.
It reads the projects that a token lost at its trade (`Caller.RefusedProjects`) from an answer that has `issued_projects` without being asked, and none from any other.

A live Dispatch answer decides access.
A stored or remembered refusal removes a project only when it is surely later than the token (`packages/envoy/ARCHITECTURE.md`, "Delegated credentials"); an earlier refusal keeps the project without a usable check time.
Other saved verdicts keep their original question time.
`projects_checked_at` is the oldest such time among all issued projects, including effective refusals, in Unix milliseconds.
Only a token with no issued project or no person uses the introspection time without a project check.
A verifier cache preserves this field unchanged.

The listener writes that time, the issued projects and those among them the answer leaves out with a registration or landed role claim.
What it does with them is in `packages/envoy/ARCHITECTURE.md`, "Invariants".
New listeners reading an old Cipher answer wait on private mail until Cipher is upgraded; old listeners receive the old answer form from a new Cipher.
Deploy both before enabling private-project switching.

## The word of a listener that serves

A holder that serves sessions on the old mail path names the requests that make it serve (`Options.ServesSession`).
The question about such a request says `envoy_serves=legacy` beside `envoy_path=stored`, so the broker can store the path before the session is served.
It goes out only once the request's proof is checked: the broker stores the path on that word, and a copied token without its key must store none.

The proof is checked against the key that the broker names for the token.
For a token whose key it does not know, the verifier therefore asks for the key alone, with the token and no other field, checks the proof, and asks again with the word.
It remembers the key, which the token keeps for good, so a later request whose answer ran out checks its proof first and asks once.
It forgets the key where the proof or the question that decides fails: a token that has ended is then refused at the question for its key, and no proof of it is stored.
A process starts without any key, and keeps one at least until `CacheCapacity` other tokens have asked since its last use.
No request is decided on the first answer, and it leaves `envoy_projects` out: the broker then asks Dispatch about the person's projects for the second one, the answer that decides.
An answer that names another key than the proof held is refused.

The verifier keeps one answer for each token and notes whether its question said so.
An answer with the word decides every request; one without it decides no request that serves, and such a request then asks anew.
A question without the word that is still on its way does not answer it either.

A `403` with the code `ACCOUNT_LACKS_POWER` means that the holder's account may not say the word.
The verifier then asks once more without it, within the same five seconds as the question with the word, and calls `Options.ServesUntold`.
A broker from before the word passes over it.

## The revocation model

`revocation.qnt` states the revocation bound: a holder of a broker answer admits a revoked token at most 10 seconds after the revocation commits.
It is a bounded Quint simulation, not an exhaustive proof.

### What it models

- Three holders of answers about one access token: two `ciphertoken.Verifier` holders, Dispatch's and the Envoy listener's, and a batch renewer of `POST /v1/oauth/introspect/batch`.
  The airlock's next request for one grant is the fourth holder.
- One step is one second of the commit clock, the broker's and the primary database's time.
- Each holder has a monotonic clock of its own.
  It never runs back, and at every second it reads within 1 second of the commit clock (`SKEW`), so an interval it measures may be up to 2 seconds off.
- A holder sends an introspection, and the broker writes the answer from the primary as it stands at that second: live until the revocation commits, and not live after it.
  Alternating sends carry six seconds (`MAX_VALID`) or the historical eight (`MAX_ACCEPTED_VALID`).
  Both have at most six seconds of usable lifetime.
  The answer is on its way for 1 to 4 seconds (`MAX_FLIGHT`), under the 5-second window ciphertoken gives one introspection.
- A verifier makes one request a second.
  A request that finds no kept answer before its deadline sends an introspection and waits on it.
  The arriving answer decides the waiting request and is kept until its deadline, the send plus its validity on the verifier's clock.
  Later requests are admitted from the cache until that deadline.
- The batch renewer renews every 4 seconds of its clock, and at once when it keeps no live answer.
  It admits a request in each second it keeps an answer before its deadline.
  An arriving live answer replaces the kept one, and an arriving refusal drops it.
- The revocation of the token and of the grant commits in a second in which a holder sent an introspection, after that send.
  The broker's answer to that send is live and still on its way when the revocation commits, and the holder keeps it when it arrives.
  A commit in any other second gives every holder the same answers as a commit at the last send before it, and the bound counted from that earlier second is the stricter.
- The airlock reads the grant's state on the primary for its request in each second.
- A reconciler evicts each holder's kept answer while it runs, once the revocation has committed.
  It never touches an answer on its way.
  It may stop in any second, and then it stays stopped.
- `bounded`, the invariant: no holder admits the revoked token more than `BOUND` = 10 seconds after the commit, and the airlock admits no request of the revoked grant after it.
  It reads no state of the reconciler.
  Its airlock half holds by construction: the airlock reads the grant as it stood when the second began, the commit revokes the grant in the second it lands, and that second is not after the commit, so no state the simulation reaches can break it.
  The conjunct stays so that `bounded` states the whole bound, and `TestARevocationStopsEveryHolderWithinTenSeconds` in `cmd/cipherd`, a live test, is the evidence that the airlock refuses a revoked grant.
- The module `revocation` counts each answer's validity from the holder's send, as the holders do.
  The module `countFromAnswer` is the mutant that counts it from the answer's arrival.

### How it is checked

`revocation_model_test.go` runs the sampled and extreme-skew modules through `modelreplay.Quint` (`packages/envoy/modelreplay`).
Each run exports every sampled execution with all 40 steps.

- `TestTheRevocationModelHoldsItsBound` runs `revocation` at seed `0x7125`, 24 samples, 24 traces and 40 steps.
  It checks `bounded` in Go on every state of every trace.
  It replays each second of the two verifier holders against an actual `ciphertoken.Verifier`, whose elapsed clock is the holder's clock (`SetElapsed`).
  The verifier must decide each request as the model does, and send an introspection exactly where the model sends one.
  No production holder has a reconciler, so the replay stands in for a sweep by building the verifier again.
  The traces must keep an answer that was on its way across the commit and admit a request on it after the commit.
  They must also commit a revocation after the reconciler stopped.
- `TestAModelCountingFromTheAnswerBreaksTheBound` runs one deterministic extreme-skew schedule twice through the same transition function.
  Both runs use a four-second flight, a clock one second ahead at arrival and one second behind later.
  `sendFromExtremeSkew` stays within ten seconds and replays against the actual verifier.
  `countFromAnswer` must admit eleven seconds after the commit.
  The actual verifier must stop where that mutant keeps an answer past its send plus its usable validity, and refuse the request the mutant admitted late.
- The manifest's `ci` and `deep` depths simulate `bounded` in `revocation`.

Install the pinned Quint as [Tools](../../../../tests/models/README.md#tools) says, then run from the repository root:

```sh
go -C packages/envoy test -tags testhooks -count=1 -run '^(TestTheRevocationModelHoldsItsBound|TestAModelCountingFromTheAnswerBreaksTheBound)$' ./internal/ciphertoken
```

### What it leaves out

- It checks only the states of the traces it samples, at fixed seeds and bounds.
  No TLC run checks it, so it is not exhaustive verification.
- One token and one grant.
  It has no cache capacity, no single flight between holders, no rate limit, no broker that fails or refuses an introspection, and no answer that names no validity.
  Live answers carry six or eight seconds; both are reused for at most six.
- The word of a listener that serves.
  A question with it can go out while an answer without it is kept, and each of the two answers is held to its own send.
- Whole seconds: one request a second, and answers that take whole seconds on their way.
- The broker reads the primary at the moment of the send.
  A later read only shortens what a live answer covers, because its deadline stays the send plus its validity.
- An open airlock call, which ends within 15 seconds, the NATS auth service and the hub are not modelled.
  The reconciler stands for a sweep that no holder needs, and the model says nothing about a NATS kick, which is not built.
- The batch renewer and the airlock's request are held to the bound and not replayed.
  `TestARevocationStopsEveryHolderWithinTenSeconds` in `cmd/cipherd` drives both, with a verifier, on the compiled broker.
