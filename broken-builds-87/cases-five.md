# K14

## What happens (version 87)
The host has heard that a role is lost to another session. That session releases it. Twenty minutes later the connection breaks. In a second run the rights change. In a third a claim from before the loss arrives late, after the other session's release, and the heartbeat's `read` names this session and process as the holder. In a fourth the host claims a role that it holds, and that claim gets no answer; a heartbeat's `read` that went out after it confirms the hold, and another session takes the role. It is played again with a `read` that went out before the host's word: the claim's repeat is refused in the other session's name, and a `read` after that, if one goes, has no answer. In a fifth the host claims by force, the `read` before it names this session, and the host hears `held`; the library's soft claim after that is lost on its way, another session takes the role, and the host hears `lost` before that claim's next try. In a sixth a receipt is answered `superseded` while the host's claim has no answer, nobody can say who holds the role, and the host hears `lost` without a name; then the claim is refused in B's name

## What must hold
No claim goes out for the role, and the host hears nothing new. In the third run the library releases that epoch, so another session can claim. When the host then asks for the role, it is claimed and held. In the fourth the claim does not go again after that `read`, the host hears `lost` with that session by the next look, and no claim follows. In its second play the repeat goes, and the host hears `lost` with that refusal. In the fifth the soft claim does not go again after `lost`. In the sixth the host hears `lost` with B, since that answer ends its wish

## Broken builds that version 87 names
- K14-v87-1 [old, skip] One that claims every role that was ever named on each new connection
- K14-v87-2 [old, skip] one that claims softly in the third run, since the host once named the role
- K14-v87-3 [old, skip] one that leaves the lease as it is there, so that nobody else gets the role
- K14-v87-4 [NEW] one that claims by itself after the refusal in the fourth run, or sends its own soft claim again in the fifth
- K14-v87-5 [NEW] one that says nothing in the sixth: the host waits for a role that nobody asks for any more

# K20

## What happens (version 87)
The host claims a role by force under rights that do not reach it, and hears `not_allowed`. An hour later the rights reach the role, which another session holds. In a second run nobody holds it. In a third the claim by force has no answer, and goes again under rights that do not see the role. A page says `not_allowed`, and the host hears it. Then the rights come back, while another session holds the role. In a fourth run the hold ends by `superseded` and its `read` has no answer; the host claims by force, hears `lost` for the old epoch, and then a `read` says `not_allowed`; an hour later the rights are back, and nobody has the role. In a fifth the host has heard `lost` with B, and then the rights shrink and come back, while nobody has the role. In a sixth the role is not allowed, its release is answered `superseded`, the `read` after that has slow answers, and the rights come back while nobody has the role. In a seventh B holds the role and is known, the host claims and hears `not_allowed`, the rights come back, and the library's own claim is told to wait 30 minutes. In an eighth the rights are back after a `not_allowed`, and the library's own claim wins epoch 1, but that answer is slow; B takes the role and lets it go, a `read` says "nobody, epoch 2", and then the `held` 1 comes. The ninth is the eighth, but B has the role when that claim comes, and the slow answer is a refusal in B's name

## What must hold
A soft claim goes. In the first run the other session keeps the role, and the host hears who holds it. In the second the host holds the role. The third ends as the first. In the fourth a soft claim goes once the rights are back, and the host holds the role: that `lost` answered no wish. In the fifth no claim goes out, since the wish was over. In the sixth the soft claim goes 5 seconds after that `read` went out at the latest, and the host holds the role. In the seventh the host hears `lost` with B by the next heartbeat's `read`, and that claim goes out no more. In the eighth and the ninth one more soft claim goes, and the host holds the role in the end

## Broken builds that version 87 names
- K20-v87-1 [old, skip] One that claims by force then: it takes the role from a session at work, on a wish whose end the host has heard
- K20-v87-2 [NEW] one that is silent in the fourth: nobody has the role, and nobody asks for it
- K20-v87-3 [NEW] one that claims in the fifth
- K20-v87-4 [NEW] one that sends no claim in the sixth until a `read` is answered
- K20-v87-5 [NEW] one that goes by when it first knew the holder in the seventh: the host hears nothing for half an hour
- K20-v87-6 [NEW] one that waits for an occasion in the eighth and the ninth: nobody has the role, and nobody asks for it

# R10

## What happens (version 87)
A body in a known `format` that does not parse. In a second run the program ends after the library has met the body and before the host has saved the word on it

## What must hold
A refusal as `unreadable`, and the next message comes. The host hears once for each such message that one could not be read, with the role and without its content. The refusal goes out only once the host has saved that word; if it can't, the word comes again after 5 seconds. Whether the mail behind it goes on meanwhile stays free. In the second run the message comes again at the next start, and the host hears of it once. If the program ends after the save and before the refusal has its answer, the message comes again too, and the host knows by its record that it has said it

## Broken builds that version 87 names
- R10-v87-1 [old, skip] One that waits for it
- R10-v87-2 [NEW] one that tells only the sender
- R10-v87-3 [NEW] one that refuses first: in the second run the message is gone, and no agent ever hears of it

# R21

## What happens (version 87)
The host takes no `steer`. After the claim a message asks for it, a second one has a mode that cannot be read, a third has none, and an ordinary one follows each. In a second run the host takes the mode when the message is given, puts the message off, and takes it no more after that. In a third the host has handled and recorded a `steer`, the program ends before its receipt goes, and the next one's host takes no `steer`

## What must hold
The first two end as `host_refused`, without a call to the host; the third and the ordinary ones are given. In the second run the message is refused at its second hand-over. In the third the message comes with its mark, the host knows it, and the receipt goes

## Broken builds that version 87 names
- R21-v87-1 [NEW] One that gives a message with a mode that the host does not take
- R21-v87-2 [NEW] one that judges it once, when the message arrives
- R21-v87-3 [NEW] one that refuses a message without a mode
- R21-v87-4 [NEW] one that refuses the finished message in the third run: its sender hears "refused", and may send it again

# G2

## What happens (version 87)
A newer `gap_at` comes while the older one is put off. In a second run the hold ends before the older gap is saved, the same session wins a new hold, and its first page names only the newer one. In a third and a fourth run a lost connection and a change of rights stand in place of the lost hold. In a fifth run the role stays with another session for a while, and then this session gets it again. In a sixth the program crashes between the two gaps, and the next one holds the role

## What must hold
The host gets the newer one too. In the second to the fifth run it saves both, the older one first, and each comes until it is saved. While the role is not held no gap comes. In the sixth run the newer one comes until it is saved, and that is enough

## Broken builds that version 87 names
- G2-v87-1 [old, skip] One that keeps the first alone
- G2-v87-2 [NEW] one that drops the older one at a lost hold, a new connection or new rights
- G2-v87-3 [NEW] one that gives a gap while the role is not held
- G2-v87-4 [NEW] one that gives none after the crash. A judge that takes a lost hold for the end of the session, or that passes the sixth run although no gap of that time or later is saved

# P4

## What happens (version 87)
The service said "ask again in 60 seconds", and the connection breaks after 10. In separate runs a role call receives a wait of exactly one day and of 30 days, with a nonzero random part. Repeat with reconnect or new rights while it waits

## What must hold
The next request goes after the 60 seconds, not before. In both day-bound runs the request goes at 24 hours, neither earlier nor later. Reconnect and rights do not reset or shorten that deadline

## Broken builds that version 87 names
- P4-v87-1 [old, skip] One that asks at once
- P4-v87-2 [NEW] one that caps the named wait before adding jitter and waits longer than 24 hours

# P8

## What happens (version 87)
No heartbeat is answered for an hour, while the role calls are. In that hour the host asks for one more role. In a second run no heartbeat is answered either, and the connection breaks each minute for 20 minutes. In a third the host has heard the word, the connection breaks, and on the new one each heartbeat is answered

## What must hold
The roles stay, reads and receipts go on, and the claim of the new role goes at once. No wait of the heartbeat is longer than 30 seconds, and the host is told once. In the second run it hears the word after two minutes as well. In the third it hears that the session moves again

## Broken builds that version 87 names
- P8-v87-1 [old, skip] One that gives the roles up
- P8-v87-2 [old, skip] one that holds back the claim or the receipts
- P8-v87-3 [NEW] one that doubles its waits without the bound of 30 seconds
- P8-v87-4 [old, skip] one that counts anew from each connection, or forgets with the connection what it has said

# P15

## What happens (version 87)
The session's title is longer than the form of the presence allows. In further runs it holds a line break, a colour code or half a character, the tmux place has a window name that is too long, and each of these comes while the session works. Further runs give the directory an oversized value, a control character and a broken character. In the last runs the session's id or its process does not fit

## What must hold
Except in the identity runs, the heartbeats go out, with descriptive text fitted or the tmux place left out, and the roles stay. The directory follows the title's fitting rule, without changing a session or process identity. One line in the log names the changed field and its length, never its text. In the identity runs the host is told at once, with the field as the reason, and no presence is sent

## Broken builds that version 87 names
- P15-v87-1 [NEW] One that sends no heartbeat because a descriptive field does not fit, so that the session looks gone
- P15-v87-2 [old, skip] one that cuts in the middle of a character
- P15-v87-3 [NEW] one that writes a title or directory into the log
- P15-v87-4 [NEW] one that changes a session or process identity to make it fit

