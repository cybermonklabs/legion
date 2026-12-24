import type { ProseMirrorNode } from "@legion/proof-editor/display";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import {
  createHeadlessProof,
  type HeadlessProofEditor,
  type RawHtml,
  type SoftBreaks,
} from "@legion/proof-editor/headless";

import { compiledBlockSchema } from "../doc/schema";
import { endsInOpenMermaidFence } from "./mermaid-diagrams";
import type { WorkerReply } from "./worker-queue";

export interface ParseRequest {
  id: number;
  markdown: string;
  rawHtml: RawHtml;
  softBreaks: SoftBreaks;
}

export interface ParsedBody {
  doc?: DocumentJSON;
  openMermaidFence?: boolean;
}

export type ParseReply = WorkerReply<ParsedBody>;

interface WorkerScope {
  addEventListener(type: "message", listener: (event: MessageEvent<ParseRequest>) => void): void;
  postMessage(message: ParseReply): void;
}

function answerParseRequest(
  { id, markdown, rawHtml, softBreaks }: ParseRequest,
  proof: HeadlessProofEditor
): ParseReply {
  let parsed: ProseMirrorNode;
  try {
    parsed = proof.parseMarkdown(markdown, softBreaks, rawHtml);
  } catch {
    return { id };
  }
  return {
    doc: parsed.toJSON() as DocumentJSON,
    id,
    openMermaidFence: endsInOpenMermaidFence(parsed, markdown, (source) => {
      try {
        return proof.parseMarkdown(source, softBreaks, rawHtml);
      } catch {
        return undefined;
      }
    }),
  };
}

if ("WorkerGlobalScope" in globalThis) {
  const scope = globalThis as unknown as WorkerScope;
  let engine: Promise<HeadlessProofEditor> | undefined;
  scope.addEventListener("message", (event) => {
    engine ??= createHeadlessProof({ blockSchema: compiledBlockSchema, readOnly: true });
    const request = event.data;
    void engine.then(
      (proof) => {
        scope.postMessage(answerParseRequest(request, proof));
      },
      (error: unknown) => {
        setTimeout(() => {
          throw error;
        });
      }
    );
  });
  scope.postMessage({ ready: true });
}
