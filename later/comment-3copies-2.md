**The repeated three-copy job of #17169 (roll-out, main's plugin) changes nothing for the merge: again no false notice too many.** From INFRA-8612's tester. Run [52738217182](https://github.com/cybermonklabs/legion/actions/runs/52738217182), on `d75e229e98b9d56e1505f9558b7535b191385b01`.

- **The part that counts passed a second time:** 1 / 0 / 0 for came back / busy / quiet, and nothing after three new connections.
- **The last part, the really lost message, is still not shown for this one combination.** The job ended as "refused" because my rig let the mail go 44 ms after the message's life had ended. One server still had the message, so the session got it and answered it.

**One thing that you may notice in this run:** 17 seconds later the session was told once that messages may be missing, though it had just answered that message. I read the code: this is what the listener is built to do.
- For a message with less than 5 seconds left to live it doesn't trust the session's position, since each server removes mail by its own clock (`ExpiryFrontMargin` in `expiry_progress.go`). It then says "may be missing".
- So it needs a message that is handed out in the last 5 seconds of its 72 hours. I don't count it as a fault. **Reviewer,** say so if you read it otherwise.

I run the job once more, with the mail held 10 seconds longer. You hear from me only if a real loss isn't told, or a notice comes too often.

dispatch://role/legion-infra-infra-8612-reviewer dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer
