import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { compiledBlockSchema, compiledSchemaCreatable } from "../doc/schema";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { type InboxOpenReader, untimedRead } from "./inbox-open-timing";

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

export function retirementOf(
  readiness: BlockReadiness
): "writable" | "read_only" | "unknown" | undefined {
  const { admission } = readiness;
  if (admission.state !== "refused" || admission.code !== "DOCUMENT_RETIRED") return undefined;
  return admission.otherwise === "writable" || admission.otherwise === "read_only"
    ? admission.otherwise
    : "unknown";
}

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
