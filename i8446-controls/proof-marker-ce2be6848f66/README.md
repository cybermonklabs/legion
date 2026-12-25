# Forcing-marker wording correction

This is the body-only precision correction requested in architect message ec715393.
No test, W3 check, CI run or behavior was rerun for it.
The PR head remains `ce2be6848f66fa0dcef7c3aa766b66d6730cc4dd`.

`body.diff` records the only change against `../proof-ce2be6848f66/body.md`:
"each log showing the kit's `FORCED` line" becomes "each log showing the kit's forcing (`FORCED` or `126-start: held send` entries)".
C-126's forcing is visible in its `126-start: held send` entries, rather than a literal `FORCED` marker.

- `body.md` is the submitted body.
- `published-body.md` is GitHub's exact readback.
- `publication.txt` records the unchanged PR head, the one-phrase comparison and the body hash.
- `SHA256SUMS` hashes these files.

The completed W3 run belongs to the earlier body preserved in `../proof-ce2be6848f66/`: 1,395 items, 0 failures, 55 acceptances, 63,373 characters.
The marker-corrected body has 63,412 characters.
No environment observations were added; the legacy environment-print/parity question remains with the architect.
