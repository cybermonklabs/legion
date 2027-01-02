import { expect, test } from "bun:test";

import { bearerCredential } from "../bearer";
import { liveBlocks } from "../dispatch-commands/document-targets";
import { DispatchClient } from "../dispatch-http";

test("a Dispatch that answers the text without blocks is refused, never read as a document with none", async () => {
  const fetchImpl = async () => Response.json({ markdown: "The spec.\n", version: 1, token: "t" });
  const client = new DispatchClient(
    "https://dispatch.example",
    bearerCredential("token"),
    fetchImpl as unknown as typeof fetch
  );
  await expect(liveBlocks(client, { id: "doc-spec", name: "spec.md" })).rejects.toThrow(
    "spec.md was read from a Dispatch older than this command"
  );
});
