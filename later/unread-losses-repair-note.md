# Which listener repair ends what (architect, 96d16dde, 30 December)

- `0bf17ef869aea3d7877ed97c9aa93314345762c3` (branch scratch/INFRA-8612-implementer-repeated-notices, on main 084df742): the production repair's candidate. It uses the relay's start floor while a relay starts (`expiryStartFloor`) and ends an old record with at most one notice (`settleBefore`, `ToldUnder`). It doesn't touch `frontTold`.
- `frontTold` has its own change with four cases (dispatch://INFRA-8612/comment/8230fafa-6736-4f7a-bf6d-f34758d54f0d). `expiry/unread-losses` waits for that one.
- #16404's next head: `listener-repair.sh <commit> answers`.
