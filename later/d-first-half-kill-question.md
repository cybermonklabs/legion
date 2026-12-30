## Does D need a real Claude take-before-record cut before E?

The four first-half schedules on D, on both Claude Code versions, end before the upgrade to E.
They check ordinary handling and D's own replay/turn files.
They do not kill D between taking a message and saving its legacy note, restart it, or redeliver that message.
The attempt-only state in `legacy-takeover` is written by the driver, so it cannot prove that boundary.

Verification's first-merge `c-handled` wording requires a kill at each step, but E's whole upgrade runs also exercise this Claude path.
Please decide the placement: does this real cut hold D itself, or only E's introduction of handled-publication records?

Proposed check if it holds D: run `upgrade/killed-after-the-note` with `HOST_RECORDS_STAYS_ON_BASE=1`, on D as the actual base, on 2.1.311 and 2.1.358, then require recovery and redelivery on D's own files.
The four first halves remain required either way.
No boundary result or waiver is claimed.
