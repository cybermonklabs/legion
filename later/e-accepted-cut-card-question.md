## Accepted-before-note cut: terminal outcome needs a ruling

The accepted-before-note fixture will require one card, as the architect instructed in Envoy message `da158fcb3d259293dc47b209341d870c` following [the E cut placement ruling](dispatch://INFRA-8612/comment/45aaf7a0-1b48-40e1-a106-b56a84beeba4).
Source reading found two details that affect that oracle; nothing has run.

At D `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`, `packages/pi-shared/src/accept-user-turn.ts:226` saves the handled key before `acceptMessageDelivery` at line 260.
Therefore the correct cut has that early handled key present, a real successful acceptance, no `.taken` note, and no conversation line.
Requiring the early key to be absent would refuse every genuine D run.

In `packages/claude-envoy/src/user-turn-router.ts:888-891`, an already-accepted attempt returns a card in a bridge inbox (`inPane`), but the terminal path uses `shown.body` as the person's own words when the attempt is not answered and Dispatch has `accepted_at`.
`PrepareEAcceptedCut` also read that branch in older E `8c04f611`.
This is a source prediction, not an observed E result.

Does the required terminal outcome remain one card, making one own-words row a product defect, or may a terminal show the person's own words once?
The fixture retains the one-card rule until the recorded answer changes it.
The bridge rule is not in question.
