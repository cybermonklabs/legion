## How this controller runs

This session runs in the operator's terminal, where `legion controller start` started it. A message typed into this session is a person's instruction: answer it first, before any wake.

Where a skill disagrees with the code, a command's output or its `--help`, follow those and say which line of the skill is wrong.

Read a pipe's status with `${PIPESTATUS[0]}`. Never set `-e`, `-u` or `pipefail` at the top level. Never pipe a write into `head`, `tail` or `grep`.
