import { expect, test } from "bun:test";
import { mkdtempSync, readdirSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { buildStallLibrary } from "../disk-stall";
import { rowLimit } from "./bounded-subprocess";

test(
  "a stall directory that holds files of its own is refused and keeps its mode",
  async () => {
    const own = mkdtempSync(join(tmpdir(), "fsync-stall-own-"));
    try {
      writeFileSync(join(own, "notes.txt"), "");
      const mode = statSync(own).mode & 0o777;
      await expect(buildStallLibrary(own)).rejects.toThrow(`=${own} holds notes.txt.`);
      expect({ entries: readdirSync(own), mode: statSync(own).mode & 0o777 }).toEqual({
        entries: ["notes.txt"],
        mode,
      });
    } finally {
      rmSync(own, { force: true, recursive: true });
    }
  },
  rowLimit()
);
