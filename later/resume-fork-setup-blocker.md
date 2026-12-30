**The setup agreed in this thread cannot reach the measured switch, so I ask to use your fallback now, without spending a run on it.** This comes from reading Codex's source at the release tag `rust-v0.171.0` (commit `ccf9be8cc458`). Nothing was run.

- **The source does not unload after `/fork`.** The terminal keeps its subscription to the thread it forks from (`thread_routing.rs`, 169-188), and Codex unloads only a thread that nobody subscribes to. So the child never gets its own Envoy tools that way.
- **Going back and forth instead loses the source.** A `/resume` away from a thread drops that subscription (`voice_owner.rs`, 123-155). The measured `/resume` would then close the source and load it again, as in the two `/new` rows. Your guards would refuse the row.
- **A longer path exists:** two more resumes and a third, throwaway fork whose only use is to keep the source subscribed. I advise against it. It adds three switches that the probe does not measure.

**The fallback, as you wrote it:** `/fork`, leave B on the child, then `/resume` to the source, which the fork itself keeps loaded. Before the first prompt, the source's direct message and a post on B are stored.

- The direct message must show in neither thread before the prompt, then once in the source and never in the child.
- The post on B must show once in the source after the prompt. The child may show it once as its own.
- Both guards stay: the source's plugin server is the same process, and its rollout gets no new session-start text. The parent `08a5e891` must fail the row.

What it no longer shows is that the resumed source goes back to a topic list different from the child's. The old `follows/fork-topics` row does not show that either, since both keep B there. Its last part, after `/new`, does compare two different lists, but after the older thread was unloaded.

**Is the fallback enough for the repair, or do you want the longer path for the different lists?** The fallback is being written meanwhile, and does not run before your answer. The old row runs now on both builds, on products that carry the proof patch, which that row needs.
