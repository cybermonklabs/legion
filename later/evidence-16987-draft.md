## The Oh My Pi change #16987 at `3600514b`: its four new rows

- **Product:** `3600514bedbfb65253bb148cef7c9eac5ff254c7`. Parent: `3931362c75ec1a920e0753cf3cc908b18d96cd5e`. Driver: `113117e71db54e9f8d121713b6019c3ed5030cef`.
- **This is not a pass of #16987.** [Its review](https://github.com/cybermonklabs/legion/pull/16987#pullrequestreview-6557061259) asks for one change, so these rows run again at its next head, with 108 jobs of the older Oh My Pi rows that the change can reach.
- Each row ran with the session's records in a file and in a database. Head: [52710294427](https://github.com/cybermonklabs/legion/actions/runs/52710294427). Parent: [52710368744](https://github.com/cybermonklabs/legion/actions/runs/52710368744).

| Row | What it shows | Head | Parent |
| --- | --- | --- | --- |
| `repeat/typed-retry-after-a-kill` | A kill loses the line of a person's typed message. Its Retry shows once and says that it may be a repeat | Pass | Red: "The Retry of a message that the agent may have had before a kill came without the line that it may be a repeat" |
| `stop/saved-before-not-known` | A Stop stands in the session's records before Dispatch is told that the outcome is not known | Pass | Pass, so only its control proves it, and only with the database |
| `lost-record/pi-child-answers-late` | A message to a subagent stays open until its model has answered. After two stops without an answer the main agent gets it | Pass | Red: "Envoy was answered done for a message that the subagent's model had not answered and that the main agent had not got" |
| `follows/pi-saves-refused` | `envoy_subscribe` answers in time while the records can't be saved | Pass | Red: "envoy_subscribe kept the agent's turn waiting for 30087 ms while the session's store gave no answer" |

| The broken rule | Row | Result |
| --- | --- | --- |
| A follow waits ten minutes for its save | `follows/pi-saves-refused`, database | Red, [52712545053](https://github.com/cybermonklabs/legion/actions/runs/52712545053): the turn waited 30074 ms |
| A Retry never says that it may be a repeat | `repeat/typed-retry-after-a-kill`, file and database | Red, [52712975820](https://github.com/cybermonklabs/legion/actions/runs/52712975820): the same sentence as on the parent |
| Dispatch is told of a Stop before it is saved | `stop/saved-before-not-known`, database | Red, [52713100110](https://github.com/cybermonklabs/legion/actions/runs/52713100110): "Dispatch was told that the outcome is not known before the session's own records held the Stop" |
| The main agent doesn't get what a subagent had twice | `lost-record/pi-child-answers-late`, file | Red, [52712735454](https://github.com/cybermonklabs/legion/actions/runs/52712735454): "The main agent did not get the message that its subagent had twice and did not answer" |
| The main agent gets it after the first stop | `lost-record/pi-child-answers-late`, file | Red, [52712879618](https://github.com/cybermonklabs/legion/actions/runs/52712879618): "The main agent got the message before its subagent had stopped twice without an answer" |
| A model error counts as an answer | `lost-record/pi-child-answers-late`, database | Red, [52712401922](https://github.com/cybermonklabs/legion/actions/runs/52712401922): the same sentence as on the parent |

**What these rows don't show:** the first attempt's late copy after its Retry shows the same words a second time, both times with the line that they may be a repeat. The rows accept that, because no written rule covers this order.
