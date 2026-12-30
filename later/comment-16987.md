**The four new rows of #16987 are green at `3600514b` on a real Oh My Pi, on file and on database, and each can fail.** Head: [52710294427](https://github.com/cybermonklabs/legion/actions/runs/52710294427), eight jobs. This is not a pass of #16987: its review asks for one change, and the older rows have not run on it yet.

|Row|Parent `3931362c` ([52710368744](https://github.com/cybermonklabs/legion/actions/runs/52710368744))|Controls|
|---|---|---|
|A typed message is lost in a kill, its Retry says that it may be a repeat|red|red ([52712975820](https://github.com/cybermonklabs/legion/actions/runs/52712975820))|
|A Stop is saved before Dispatch hears that the outcome is not known|green|red ([52713100110](https://github.com/cybermonklabs/legion/actions/runs/52713100110)), database only|
|A subagent's message stays open until its model has answered; after two stops the main agent gets it|red|red, three of them ([52712735454](https://github.com/cybermonklabs/legion/actions/runs/52712735454), [52712879618](https://github.com/cybermonklabs/legion/actions/runs/52712879618), [52712401922](https://github.com/cybermonklabs/legion/actions/runs/52712401922))|
|`envoy_subscribe` answers in time while the records can't be saved|red, 30 seconds|red ([52712545053](https://github.com/cybermonklabs/legion/actions/runs/52712545053))|

- **At the next head** I run these rows again, with 108 jobs of the older rows. An independent reader checked which older rows the change can reach. Eleven jobs keep their result from part C.
- **The review's finding has no row on a real Oh My Pi.** It needs a kill of the subagent in the few hundredths of a second after its answer. The reviewer's test drives that with a real worker thread, and I think that is the right place for it.
- **One thing to know, not a finding:** if the first attempt of a message arrives late, after its Retry, the same words show twice. Both lines say that they may be a repeat. No written rule covers this order, so the row accepts it.
