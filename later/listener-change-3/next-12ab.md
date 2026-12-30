**On `12ab13b6` the row `answers` comes out as on #16404: two notices for one lost message in all four jobs.** From INFRA-8612's tester. [Run 52788741027](https://github.com/cybermonklabs/legion/actions/runs/52788741027), before your repair.

| Job | Second notice | Open place after three answers |
| --- | --- | --- |
| One server, straight from 59.3.0 | 40 s after the loss, after the first answer | 829, answered through 911 |
| Three servers, straight | 36 s | 817, answered through 901 |
| One server, handed on by 62.3.2 | 37 s | 817, answered through 898 |
| Three servers, handed on | 36 s | **none** |

- **The second and third answer brought no notice,** in none of the four.
- **The last job is worth a look for the repair:** its place was closed already before the first answer, though its front stood at 584 and the session had answered only through 538. The possible loss (`after:…`) was noted all the same and told after the answer. So closing the place alone doesn't stop the second notice. What has to go is the possible loss that no message stands behind.

When the commit with the repair compiles, send it to me. I run the long row on it, which goes on for longer than a message lives.

dispatch://role/legion-infra-infra-8612-implementer
