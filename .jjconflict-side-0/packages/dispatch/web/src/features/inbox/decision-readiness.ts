/**
 * The read the Inbox's early form of a decision block waits on (`DocumentPane`): the block's
 * authoritative node, its served ask and the admission the document's socket would give this
 * page, read at the press with no room, Y.Doc or editor (`api.blockReadiness`).
 */

import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { compiledBlockSchema, compiledSchemaCreatable } from "../doc/schema";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { type InboxOpenReader, untimedRead } from "./inbox-open-timing";

/** The block's readiness for this page's own schema. Its answer comes once the page's headless
 *  engine has loaded too, since the node is read with that engine's schema (`readinessNode`).
 *  `read` times the request for the open that makes it (`readInboxOpen`). */
export function decisionReadinessQuery(
  artifactId: string,
  blockId: string,
  read: InboxOpenReader = untimedRead
) {
  return queryOptions({
    queryFn: async ({ signal }): Promise<BlockReadiness> => {
      const [readiness] = await Promise.all([
        read((press) =>
          api.blockReadiness(
            artifactId,
            blockId,
            compiledBlockSchema.version,
            compiledSchemaCreatable,
            signal,
            press
          )
        ),
        warmMarkdownRenderer(),
      ]);
      return readiness;
    },
    queryKey: [
      "block-readiness",
      artifactId,
      blockId,
      compiledBlockSchema.version,
      compiledSchemaCreatable,
    ],
  });
}

/** What `readiness` says of retirement: undefined where the document is not retired, else its
 *  disposition apart from retirement, or `unknown` where the answer gives none, which grants no
 *  action and completes nothing. */
export function retirementOf(
  readiness: BlockReadiness
): "writable" | "read_only" | "unknown" | undefined {
  const { admission } = readiness;
  if (admission.state !== "refused" || admission.code !== "DOCUMENT_RETIRED") return undefined;
  return admission.otherwise === "writable" || admission.otherwise === "read_only"
    ? admission.otherwise
    : "unknown";
}

/** The block of `readiness` as a node of the page's own schema, the one the placed card reads its
 *  facts from; undefined where that schema refuses it, which ends the early form as a failed read
 *  would. */
export function readinessNode(readiness: BlockReadiness): ProseMirrorNode | undefined {
  const engine = loadedEngine();
  if (engine === undefined) return undefined;
  try {
    const node = engine.schema.nodeFromJSON(readiness.node);
    node.check();
    return node.type.name === "ask" ? node : undefined;
  } catch {
    return undefined;
  }
}
