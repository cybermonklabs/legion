## Which Pi silent-store rows count for C

The ready C rows are running; this question holds none of them. The current SQL silence adaptation remains unselected scratch.

I read [the existing silence decision](dispatch://INFRA-8612/comment/bfe57643-1228-44a3-ae6a-8878c5fb4906) directly. It says: "No database variant of `outage/records-silent`: run that row once, with local files, and count it" and "Adapt nothing to the database here." Its reason is that a running Pi reads its conversation from memory; the database can hold a save, not that read. It assigns the real SQL save-recovery, commit-kill and command-start-save rows as the database proof. All three are selected in the current ready C runs.

Your later message of 21:26 says that the database silent-store row counts more. Does that replace the earlier decision, or should the existing file-boundary row plus those three physical SQL rows remain the counted proof? If it replaces the decision, please specify whether the new startup/no-mail row must hold a real SQL save or the records-store `unavailable` boundary. A synthetic read refusal cannot prove a physical database read that Pi never makes.
