**Outcome:** once a read has learned from GitHub that a repository is private, a reader without access no longer gets the lines which that read fetched, whatever other reads stored meanwhile and whichever repository has the name later.

**Why:** reads of files of one repository can overlap, and the repository can turn private between their answers. The store kept one of the answers by the reads' start times, or dropped the private one, and kept every file. The file of the read that had learned "private" then stood under another read's "public" for everyone. This is task `private-answer` of INFRA-10507, a fault found in the review of #20141.

**Change:**

- When a read learns another visibility than one that was stored while it ran, nobody knows which of the two is newer. `Publish` then ends the repository's evidence in the same transaction, as an event of GitHub does. Every Dispatch process asks GitHub again before it sends lines, also after an error of GitHub or the end of a process.
- Every answer is stored, also one that another answer or an event has overtaken, and one of a read that lost its claim. It then counts as ended evidence, and a third read that overlaps both still finds the difference. `Publish` locks the repository's generation before the claim, so that a read that lost its claim and the read that took over cannot wait for each other.
- A reader whose last check finds that the evidence has ended asks again until the 30 seconds of the read are over, and no longer gives up after two checks that other reads ended.
- A repository's name can pass to another repository, and files are stored under the name. An answer with another repository id now deletes the stored files of the name and ends its evidence. Each file also carries its id, in the database's answer and in a process's memory, and the last check sends no lines of a file whose id is not the evidence's. Before, the lines of an old private repository went to everyone once the new one under its name was public.
- An answer of GitHub without the repository's id counts as no repository in all three reads of GitHub, and the store keeps the id it knows.
- The four inline points of [the review of #20141](https://github.com/cybermonklabs/legion/pull/20141#pullrequestreview-6583406275): `takeHold` returns the take's time itself; `ReadClaim` keeps its claim in a private field; the claims' name prefix is one constant and the API tests count claims with one helper; the test hook that ends claims passes over lapsed ones.

No rule about who may see what changes, and no table changes.
