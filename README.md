# Ask-card comparison pictures at 7b06a500

`build/` holds the 25 pictures taken at `7b06a500d8f05bef1fdeae4149de07ff7ce87ba4` (cybermonklabs/legion#9383) with the demo fixture text (invented text only).
`demo/` holds the prototype pictures of the same screens, as staged for the run.
`diff/` holds the driver's comparison of each pair, and `report.md` gives each pair's share of changed pixels.

The capture is the tester's run `20261213T143819Z-7b06a500d8f0-f712` of `legion-remote-test.sh --browser` (`bun run e2e -- --project=ask-card-pictures --workers=1 --retries=0`): one test passed and 25 pictures were captured in Inter (InterVariable.ttf, fonts.conf and the demo archive staged by generation).
