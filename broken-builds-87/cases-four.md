# A1

## What happens (version 87)
A read, a claim or the heartbeat's read says `not_allowed`. In one run more the host hands the role back, the service tells that release to wait, the rights change to ones that do not reach the role, and the host claims it: the claim is answered `not_allowed`. In a last run the host hands the role back after it has heard that it is not allowed. In two runs besides, the rights come back 1.15 seconds after the word, the host claims in that moment, and B has the role by then; and they come back while a `read` from 60 seconds before the word has named another process of this session

## What must hold
If it held the role, the library releases it and sends no receipt first. It does so by `release`, also in the run more: the hand-back gave way to the claim (K5), and a `hand_back` would keep the role for a session that may not have it. It tells the host that the role is not allowed. Rule 11's `read` goes on for its time. In the last run the hand-back counts, and an epoch that is found later goes by `hand_back`. In the two runs besides, the host hears `held` or `pending` only with the answer to a call that went out under the new rights. The release goes again until it has an answer, also where a `read` said `not_allowed`

## Broken builds that version 87 names
- A1-v87-1 [old, skip] One that goes on claiming or reading mail
- A1-v87-2 [old, skip] one that gives the role up by `hand_back`
- A1-v87-3 [NEW] one that drops a word of the host because the role is not allowed
- A1-v87-4 [NEW] one that tells `held` or `pending` from what it knew before the word
- A1-v87-5 [NEW] one that sends the release only once: if that one is lost, the role stays with a session that may not have it

# A2

## What happens (version 87)
Each call is answered `unavailable` for three hours, one kind of call after the other. In a second run each claim is answered `held` and each page `claim_again`, for ten minutes. In a third run the host has heard that the role stands still, since a claim has to wait 30 minutes, and then it hears `lost`; it is played again with `not_allowed`, and with a host that lets the role go while its release has to wait 20 minutes

## What must hold
The role is still held at the end. The host was told once since when nothing moves, and once that it moves again. In the second run the host is told once after two minutes that the role stands still, and once when a page has come. In the third the word that the role moves again comes in the same moment or not at all, and nothing comes when that wait is over

## Broken builds that version 87 names
- A2-v87-1 [old, skip] One that gives the role up after some number of tries
- A2-v87-2 [NEW] one that takes a `held` or a `claim_again` for a step of the mail, and is silent for as long as that lasts
- A2-v87-3 [NEW] in the third, one that says when the named wait is over, up to a day after `lost`, that the role moves again

# K2

## What happens (version 87)
A start while the process before it still counts as live. In a second run the library's next claim is lost, and its repeat is slow on its way; meanwhile the heartbeat's `read` names that process with its epoch, the repeat is refused in its name, and then the process lets the role go. In a third run each claim is answered `held`, the read of its mail `superseded`, and the `read` after that names the other process again. In a fourth run the role is pending, each heartbeat's `read` says "nobody", and each claim is refused in the other process's name, for 20 minutes and with the longest random part. In a fifth run another session, B, is `live` and has handed the role back a minute before the host claims softly. It is played again with a B that claims the role again two minutes later, and with a host that held the role itself until B took it

## What must hold
The role is pending, not lost. Claims go after 5 seconds, with growing waits up to 60. Once it is held, the library reads from the start. In the second run the claims go on with those waits, and the host holds the role in the end. If the role is pending again less than a minute after it was last pending, the waits go on: each is longer than the one before, up to 60 seconds, whatever answered the claim in between. So they grow to 60 seconds in the third run too. A new wish of the host may begin them anew. Else a claim that is answered otherwise than by a refusal may count for these waits or not. Pending counts from the host's side: a `read` that says "nobody" does not end it, only `held`, `lost`, `not_allowed` or a word of the host does. So in the fourth run the waits go on and stay at 60 seconds and more. After such a `read` a claim may go at once only if the last one is a minute old, counted from its last try. In the fifth the host hears that the role is pending, with B, and the claims go on with those waits: the first one that comes five minutes after the hand-back wins. Where B claims the role again, the host hears `lost` with B. Where it had heard `held` before, it hears `lost` with B first, and then that the role is pending

## Broken builds that version 87 names
- K2-v87-1 [old, skip] One that tells the host that the role is lost
- K2-v87-2 [NEW] one that never claims again after that refusal, so that the role stays free and the host shows `pending` for good
- K2-v87-3 [NEW] one whose waits begin at 5 seconds each time in the third run: it claims eleven times a minute for as long as that lasts
- K2-v87-4 [NEW] one that takes that "nobody" for the end of pending: its waits begin at 5 seconds again and again in the fourth run
- K2-v87-5 [NEW] one that takes the refusal in the fifth for the end of the wish: the role is free four minutes later, and nobody asks for it

# K4

## What happens (version 87)
The answer to a claim by force is lost, and another session gets the role meanwhile. Once the `read` before it gave an epoch, once it gave none. In a third run the `read` says `no_lease`: the claim names no epoch, its answer is lost, and the `read` after it shows a lease that was released. In a fourth the `read` before the claim says `no_lease`, and the claim is told to wait 120 seconds; meanwhile another session takes the role, and the heartbeat's `read` names it. It is played again with a wait of 30 minutes, where that session has gone by then, or has handed the role back. In a fifth it is a soft claim that is told to wait; then the host claims by force, the `read` says `no_lease`, and the rest is as in the fourth. In a sixth it is a heartbeat's `read` from before the host's word that names the new holder while the claim waits. In a seventh the `read` has named B with 1001, the claim by force is told to wait, C takes the role, and a `read` names C with 1002. The eighth is the fifth, but the other session takes the role after the heartbeat's `read` and before the claim's wait is over, so that no `read` has named it. In a ninth the `read` says "nobody, epoch 1001", the claim by force is held up on its way, and C takes the role meanwhile

## What must hold
With an epoch, the same request goes again and is refused. Without one, the claim is not repeated by itself: the library reads the holder again first. In both the other session keeps the role. In the third the library claims, softly or by force with the epoch of that `read`, and the host holds the role in the end. In the fourth and the fifth no claim by force goes any more: the host hears `lost` with that session, which keeps the role. Where it has gone or has handed the role back, the host hears nothing yet, and a soft claim goes after the wait and wins. In the sixth that answer ends nothing. The library asks `read` before the claim, as in the eighth: no claim by force goes, the host hears `lost` with that session, and it keeps the role. In the seventh no claim goes any more, the host hears `lost` with C, and C keeps the role. In the eighth a `read` goes before the claim: no claim by force follows, the host hears `lost` with that session, and it keeps the role. In the ninth the claim names 1001 and is refused, C keeps the role, and the host hears `lost` with C

## Broken builds that version 87 names
- K4-v87-1 [old, skip] One that leaves out an epoch that it saw
- K4-v87-2 [old, skip] one that repeats the claim without an epoch by itself
- K4-v87-3 [old, skip] one that says `lost` in the third run, so that nobody has the role
- K4-v87-4 [NEW] one that sends the claim by force without an epoch after the wait, and takes the role from a session at work
- K4-v87-5 [NEW] one that names C's epoch at the next try, though the host's force was meant for B
- K4-v87-6 [NEW] one that sends such a claim after a wait without a new `read`
- K4-v87-7 [NEW] one that names no epoch in the ninth: it takes the role from C

# K5

## What happens (version 87)
The host releases a role and claims it again while the release has no answer. In a second run the connection breaks in between. In the first two runs the first release also arrives late, after its repeat was answered. In a third the service told every try of the release to ask again in 60 seconds. In a fourth the first try has no answer, its repeat is told to ask again in 60 seconds, the host claims, and the first try arrives 20 seconds late. In a fifth the tries of the release of epoch 1 have no answer for a minute, and then one is answered; meanwhile a `read` names B with epoch 2, and the host claims the role. It is played again with B letting the role go before that claim can go out, and with a service that then answers the claim `held` 1. In a sixth this process holds epoch 2 after a loss of the leases, the host releases, and that release is told to wait 30 minutes. A restore brings epoch 1 back for this process, and then a call for epoch 2 is answered `superseded`. It is played four times: each heartbeat's `read` names epoch 1 before that, or the restore comes after the last look; and it is the release that hears `superseded`, after its wait, or a receipt while the release still waits. In a seventh the host releases, that try is lost, its repeat is told to wait 30 minutes, and the host claims again. The eighth is the fourth, but between the host's claim and the late try a `read` names this session with that epoch

## What must hold
The claim waits until the release has an answer. The release goes again as rule 5 says, on a new connection too. Then the claim gets a new epoch, and the late release changes nothing. In the third run, where every try was told to wait, the claim goes at once, and the release does not go again. The epoch stays the same: a receipt that still waits goes on, and its message does not come again. If one try had no answer, as in the fourth, the claim waits until a release is answered: an `unavailable` is no answer here. In the fifth the claim waits 5 seconds at most, or, where the library sends the release again, until a try of it has an answer, a wait included. While B has the role, the claim is refused, and the host hears `lost` with B. Where B has let it go, the host holds the role in the end, also after a `held` 1, which the library releases before it claims anew. In the sixth a `read` goes after the `superseded`, and epoch 1 is released too, after the wait at the latest. In the seventh the mail is read from the moment at which the host hears `held`. In the eighth that `read` ends no wish, and the host holds the role in the end as in the fourth

## Broken builds that version 87 names
- K5-v87-1 [old, skip] One that sends both. One whose claim goes after five seconds without an answer: it renews the old epoch, and the late release then frees the role, although the host wants it and nobody else has it. One that looks at the last try alone: it fails the fourth run in the same way
- K5-v87-2 [NEW] one whose claim waits for a release that never goes again: the host never gets the role
- K5-v87-3 [NEW] one that asks nothing after the `superseded` in the sixth: a role that nobody wants stays with this process for good
- K5-v87-4 [NEW] one that forgets the lost try after 12 minutes in the seventh: the host hears `held`, and its mail is never read
- K5-v87-5 [NEW] in the eighth, one that takes that `read` for the answer to the claim: the late release frees the role, and nobody asks for it

# K7

## What happens (version 87)
The role was handed back, and the host claims it again. In a second run the host hands the role back and claims it by force, that claim is held up on its way, and C takes the role by force meanwhile

## What must hold
It is held with a higher epoch. In the second run the claim names the epoch that was handed back, C keeps the role, and the host hears `lost` with C

## Broken builds that version 87 names
- K7-v87-1 [old, skip] One that goes on with the old epoch
- K7-v87-2 [NEW] one whose claim by force names no epoch there: it takes the role from C

# K8

## What happens (version 87)
A process goes on in a new session. Its last session still counts as live and holds the role. In a second run that session has heard of two gaps, and its host has saved neither. In a third run the program moves the role at a `/clear` while another program's session claims it softly each second. In a fourth A holds the role, B replaces A and its claim is 2 seconds late, C replaces B meanwhile, and another program's session claims softly after A's end. In a fifth no connection stands for two `/clear`, B's claim never arrives, and C names B while the service still has A; it is played again with a service that refuses each claim in A's name

## What must hold
Every claim of the new session names the last one in `previous_session_id`, with the same `client_instance_id`, until the role is held. It gets the role at once, with a higher epoch. Later claims name no session. In the second run the new session gives the newer gap once it holds the role, until it is saved. The run passes without the older one. In the third, the fourth and the first play of the fifth the newest session holds the role in the end. In the fourth C claims only after B has had its word. In the fifth C's claim is refused in A's name, and the host asks again at once and names A, one time; where that claim is refused in A's name again, nothing more goes out by itself, and the agent hears `lost` with A

## Broken builds that version 87 names
- K8-v87-1 [old, skip] One that leaves the field out: it is refused for five minutes, and the direct mail of the last session never comes to it. In the second run one that gives no gap, since the process has heard of both
- K8-v87-2 [NEW] a program that ends the old session before the new one has had its word, or whose C claims at once and names B: the other program's session gets the role
- K8-v87-3 [NEW] one that asks again after each such refusal, without an end

# K10

## What happens (version 87)
The leases are lost again and again: each claim is held, and the read after it says `claim_again`. In a second run the host has lost the role, and the service answers each `read` with the old epoch of this session, once also after the host has claimed by force. In a third the leases are lost, and the service refuses each claim in the name of this session and process, once also after the host has claimed the role once more. In a fourth each claim is answered `held` with the same epoch, which is over, the answer to each first try comes after 61 seconds, and the answers to its repeats are lost. In a fifth the host asks each second who has the role, each claim is answered `held` with a new epoch, and each `read` names this process with epoch 1, as before the loss; it is played again with "nobody, epoch 1"

## What must hold
The claims go at once, then after 5, 10, 20, 40 and 60 seconds, each longer by up to a quarter. After a quiet minute the next one goes at once again. In the second run the library releases that epoch once for each such `read`, and the next `read` goes with the next heartbeat, or, for the claim by force, with the pauses of rule 5. In the third the claims go with the same pauses as in the first. In the fourth the pauses grow to 60 seconds all the same. In the fifth the claims go with the same pauses as in the first, each counted from the `read` that shows the doubt. In the third the host hears once after two minutes that the role stands still, and once when it moves again, also where no wish is open and the claims are the library's own

## Broken builds that version 87 names
- K10-v87-1 [old, skip] One that claims and reads without a pause
- K10-v87-2 [NEW] one that asks again at once after an answer that is worth nothing
- K10-v87-3 [NEW] in the fourth, one that takes the 61 seconds for a quiet minute
- K10-v87-4 [NEW] in the fifth, one that claims at once for each hold in doubt: five claims a second for as long as that lasts
- K10-v87-5 [NEW] in the third, one that is silent for as long as the refusals go on

