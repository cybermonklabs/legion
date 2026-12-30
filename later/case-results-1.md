**Three of the plan's cases are now confirmed on a real Codex at `a4de762f`, and plan decision 3 holds as built.** The rows for G3 and G4 needed a repair and start now.

|Case|Row|Result|What Codex or Dispatch showed|
|---|---|---|---|
|G1, step 1|`handled/worker-plugin-restart`|red, [52700554863](https://github.com/cybermonklabs/legion/actions/runs/52700554863)|A card waited in Codex's queue over a kill. After the resume it stood there twice, and it showed twice.|
|G2, step 6|`upgrade/source-event-under-another-envelope`|red, [52703797539](https://github.com/cybermonklabs/legion/actions/runs/52703797539)|A GitHub and a Slack event that today's release had shown each showed again in another envelope. New events showed once.|
|Step 3|`handled/worker-killed-before-the-add`|red, same run|See below.|
|G5, step 4|`handled/new-thread-role-waiting`|red, [52698613097](https://github.com/cybermonklabs/legion/actions/runs/52698613097) (reported before)|A card that waited with Codex at `/new` showed in both sessions.|
|Decision 3|`handled/pod-thread-archived-queued`, `handled/pod-thread-deleted-queued`|green, 52703797539|The message showed once in the new thread. In the archived thread's queue it still stands, as you decided.|
|G3, step 5|`upgrade/queue-history-unreadable-once`|runs next||
|G4, step 8|`follows/resume-hook-cut`|runs next||

**Step 3 is the worst of them, because nobody notices it.** The plugin died just before `codex queue`. The new plugin took the message again from Envoy and kept saying that it was working on it, for more than five minutes, until the row ended. It never gave it to Codex. Dispatch shows the message as sent and accepted the whole time, with no error.

**A correction to [my comment on `expiry/unread-losses`](dispatch://INFRA-8612/comment/90621677-5b66-47a3-bad0-42cf027aa006): on Oh My Pi the sharper row is green with today's listener**, on file and on database ([52704323153](https://github.com/cybermonklabs/legion/actions/runs/52704323153)). So Oh My Pi can't show whether the repair of `frontTold` works. Codex is the only host with a red run for it. I still run the row on all three hosts with the repair, but on Oh My Pi and Claude Code it only shows that nothing else breaks.
