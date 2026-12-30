**G3 and G4 are red on a real Codex too, so each case of the third review is now confirmed at `a4de762f`.** Every one has a row for part D's next head.

- **G3, step 5,** `upgrade/queue-history-unreadable-once`, [run 52707421382](https://github.com/cybermonklabs/legion/actions/runs/52707421382). At its first start the new build could not read the queue history of a message that today's release had shown. The file was readable again before the message came again. It showed twice.
- **G4, step 8,** `follows/resume-hook-cut`, [run 52709613702](https://github.com/cybermonklabs/legion/actions/runs/52709613702). After `/resume`, the first prompt's hook wrote its record and could not write the handoff. A minute after the next prompt the plugin still served the session that the person had left: the earlier one was not registered.

**For step 8:** the row makes the first of today's two writes succeed and the second fail. If your function writes the handoff first, the row refuses, and I turn the cut around. Tell me the order when you push.
