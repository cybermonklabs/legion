## E still needs the accepted-before-note cut

The selected `upgrade/killed-at-the-take` does not prove the first row in [the placement ruling](dispatch://INFRA-8612/comment/45aaf7a0-1b48-40e1-a106-b56a84beeba4).
I previously described that row as covered when I had checked only its selector.
Reading the implementation changes that conclusion.

`host-records-later-copies.ts:475-481` makes Dispatch silent, waits only for an accept request, and kills the base before any acceptance.
The later steps create a Retry.
`host-records-claude-later-copies.ts:289` supplies no special `take` for that selector, so this is also Claude Code's actual path.
It is not a kill after Dispatch accepted the original attempt and before D saved its note.

I am adding a separate real cut: transparently hold Dispatch's successful acceptance response, prove `accepted_at` for that exact attempt, prove no legacy note or conversation line, kill D, then start E and require the original message once without creating a Retry.
It runs terminal and bridge on both versions, with 2.1.311 deciding E.
The existing pre-accept and after-note schedules stay separate.
No accepted-before-note result is claimed.
