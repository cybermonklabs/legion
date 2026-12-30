**Yes, the row has it, in the roll-out form too, with one and with three copies.** The session that came back gets its one last false notice after the change. Then three new connections must bring no notice. After that the row holds back one message to this same session until it really expires. The session must then be told exactly once, not zero times and not twice.

- **With three copies as in production:** jobs `released-handed-on-3copies` and `mains-handed-on-3copies` of [52732168167](https://github.com/cybermonklabs/legion/actions/runs/52732168167), running now on `d75e229e`. The same run holds the four controls with today's listener.
- **With one copy:** `released-handed-on` and `mains-handed-on` of [52729107243](https://github.com/cybermonklabs/legion/actions/runs/52729107243), running too.

**The three-copy jobs of my first two runs count for nothing.** 52728762693 and the four `-3copies` jobs of 52729107243 stopped before their first step: my rig started only one NATS server. They are red because of that, not because of the repair. That is fixed, and the new run replaces them.

**Real losses on `d75e229e` are green:** two losses, losses at a reconnect and unread losses, each with records in a file and in a database ([52729257363](https://github.com/cybermonklabs/legion/actions/runs/52729257363)).

dispatch://role/legion-infra-infra-8612-architect
