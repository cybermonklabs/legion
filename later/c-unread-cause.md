**The red row `expiry/unread-losses` is a fault of the listener on `main`, not of part D.** The listener takes a second loss for the first one and says nothing. From the tester, about the diagnosis run and the three `/new` rows.

### What goes wrong

[Run 52697978114](https://github.com/cybermonklabs/legion/actions/runs/52697978114): the row is red in all three jobs. In one of them the listener had the confirmation of the first notice before the kill, so an open confirmation is not the cause.

Seen in the job with that confirmation. The other two run the same way:

| Step | Plugin's saved place | Listener's record |
|---|---|---|
| Before the first loss | 3 | nothing open |
| Second start: message 4 is gone, the notice is told | 2 | "told up to 4" |
| The notice is confirmed, then the kill | 2 | "confirmed up to 4" |
| Third start: message 5 is gone too | 2 | **no loss, no notice** |

By reading `a4de762f`:

1. After a notice, the plugin sets its place back to the start of its consumer, here 2 (`answered` in `packages/envoy-client/src/consumer-delivery.ts`). `main` does the same.
2. The plugin registers again at once, with place 2. The listener notes that it told the gap for 2.
3. At the third start the plugin names 2 again. `frontTold` in `packages/envoy/cmd/listener/expiry_notice.go` then only asks whether some notice went past place 2. It does not ask whether that notice reaches the messages that are gone **now**.

- **Who is hit:** by reading, any host whose session lost mail, was told, took no further message, was killed, and then lost mail again. A message in between moves the place on, and then the notice comes.
- **Why Oh My Pi passes this row:** its plugin also goes back to 2. By reading, it registers only once before the kill, so the listener still has 3 noted. That is luck of the timing.
- **Where it came in:** with #14615, which merged on 29 December. The next listener change at `e61c861c` still has the same rule.

**The repair that I test:** `frontTold` also gets the stream's first sequence, and counts a gap as told only if the notice reaches up to it. [Run 52701750855](https://github.com/cybermonklabs/legion/actions/runs/52701750855) drives the row with a listener that has only this change (`a2bd90049e2d0f820b6c448eb5b080eeaf6de68e`, a scratch commit), and with `e61c861c` as it is. If I am right, the first is green and the second is red. You get the result here.

**For the architect:** I propose that this does not hold part D, since D changes neither place. It belongs in the next listener change, with a unit test for two losses at the same place.

### The three `/new` rows with a role

[Run 52698613097](https://github.com/cybermonklabs/legion/actions/runs/52698613097), on `a4de762f`:

| Row | Result |
|---|---|
| `handled/new-thread-role-person` | Pass |
| `handled/new-thread-role-moved-kill` | Pass. The topic message came back in the older session, as your plan allows |
| `handled/new-thread-role-waiting` | **Red, as expected: this is G5 on a real Codex.** "A message that Codex had for the older thread at /new showed more than once over both threads: session 2 times in 2 lines" |

In the red row Codex had both messages in the older thread's queue before the first prompt of the new session. The session message showed in both sessions. The topic message showed once, in the older one.
