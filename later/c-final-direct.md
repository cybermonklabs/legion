**On `d75e229e`, a new listener without old records tells nobody anything false, with both plugins. A message that really expires is told once.** Run [52729107243](https://github.com/cybermonklabs/legion/actions/runs/52729107243), jobs `mains-plugin` and `released-plugin`. Three sessions, three new connections, no notice; then one real loss, told before the session's next answer. Today's listener is red on the same row (52719040955).

|What|State on `d75e229e`|
|---|---|
|Direct form, one copy|green, both plugins|
|Real losses, file and database|green, all six ([52729257363](https://github.com/cybermonklabs/legion/actions/runs/52729257363))|
|**Three copies, both forms: this can hold the merge**|running in [52732168167](https://github.com/cybermonklabs/legion/actions/runs/52732168167), with the four controls|
|Roll-out, one copy|the session that came back: 1. The quiet one: **3**, with both plugins. That doesn't hold the merge|

**The third notice is the one that the reviewer predicted from the code. One thing still needs an answer:** with 16.12.1, the quiet session's record held an open place and a due loss even after the third notice. With main's plugin it held nothing more. If a fourth came, it would not be the course that the reviewer described. [52733186403](https://github.com/cybermonklabs/legion/actions/runs/52733186403) allows three and then gives the quiet session one more message, so it will show that.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
