import { describe, expect, setDefaultTimeout, test } from "bun:test";
import { chmodSync, statSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { nkeys } from "@nats-io/nats-core";
import { readSecretFile } from "../secret-file";

// The rows wait on files, processes or local servers, which a loaded machine slows. Their bound
// is a hang guard, not a verdict, for every row of this file that states none of its own.
setDefaultTimeout(HANG_GUARD_MS);

/** The message `run` rejects with. */
async function refusal(run: () => Promise<unknown>): Promise<string> {
  try {
    await run();
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
  throw new Error("it did not throw");
}

describe("readSecretFile", () => {
  const makeDirectory = temporaryDirectories("secret-file");

  test("returns the file contents trimmed", async () => {
    const dir = makeDirectory();
    const file = path.join(dir, "token");
    writeFileSync(file, "  the-token\n");
    expect(await readSecretFile("DISPATCH_TOKEN_FILE", file)).toBe("the-token");
  });

  // Under a pane user the Legion daemon writes each pane secret 0640, owned by itself and
  // readable by the group the pane user is in, so the pane reads a file it does not own. The
  // reader holds a secret file to no mode, and this pins that.
  test("reads a group-readable file", async () => {
    const dir = makeDirectory();
    const file = path.join(dir, "token");
    writeFileSync(file, "  the-token\n");
    chmodSync(file, 0o640);
    expect(await readSecretFile("LEGION_BOOT_TOKEN_FILE", file)).toBe("the-token");
    expect(statSync(file).mode & 0o777).toBe(0o640);
  });

  test("throws naming the variable, never the path, for an unreadable or empty file", async () => {
    const dir = makeDirectory();
    const missing = path.join(dir, "missing");
    const empty = path.join(dir, "empty");
    writeFileSync(empty, "\n");
    const unread = await refusal(() => readSecretFile("DISPATCH_TOKEN_FILE", missing));
    expect(unread).toBe("DISPATCH_TOKEN_FILE names a file that could not be read (ENOENT)");
    expect(unread).not.toContain(dir);
    expect(await refusal(() => readSecretFile("DISPATCH_TOKEN_FILE", empty))).toBe(
      "DISPATCH_TOKEN_FILE names a file that is empty"
    );
  });

  // A seed pasted into the pointer in place of its path is the path, which the old text, and the
  // runtime's ENOENT text after it, both quoted; the session's notices and the model read it.
  test("a secret pasted into the pointer in place of its path is named in no error", async () => {
    const seed = new TextDecoder().decode(nkeys.createUser().getSeed());
    const unread = await refusal(() => readSecretFile("NATS_NKEY_SEED_FILE", seed));
    expect(unread).toBe("NATS_NKEY_SEED_FILE names a file that could not be read (ENOENT)");
    expect(unread).not.toContain(seed);
  });

  // A multi-line secret cannot be one bearer, and fetch's refusal of the header would quote it.
  test("throws naming the variable, never the path or the secret, for one with whitespace inside", async () => {
    const dir = makeDirectory();
    for (const contents of ["S3CRET\nnotes\n", "S3CRET TOKEN", "S3CRET\u0000"]) {
      const file = path.join(dir, "token");
      writeFileSync(file, contents);
      const message = await refusal(() => readSecretFile("ENVOY_TOKEN_FILE", file));
      expect(message).toBe(
        "ENVOY_TOKEN_FILE names a file that holds whitespace or a control character"
      );
      expect(message).not.toContain("S3CRET");
    }
  });
});
