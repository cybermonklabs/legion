Fixed in `@@HEAD@@`.

- Where the configuration has the client id alone, the window now reads the App's id from GitHub once per process. The read counts against the 60 reads of a pass, and the observation and the judgement use the same value.
- If no id is known, the write keeps the id that the same run already has. The older build's mirror did this already, and `storeVerdict` does it now.
- If the process has never learned the id and the read fails, a new run is stored with App id 0. That stands for the App that the server signs as, and the next post stores the id.

Tests: `TestTheWindowKeepsTheRunThatTheReleaseBeforePosted`, now with and without a configured id, and `TestARunKeepsItsAppWhereTheWriterCannotNameOne`. @@APP@@
