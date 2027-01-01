import type { QueryClient } from "@tanstack/react-query";
import { ApiError, priorityPatchRequest } from "../../api/client";
import { type Shape, shape } from "../writes/tab-storage";
import type { Write } from "../writes/write-rows";
import { defineWriteKind } from "../writes/write-store";

export const EDITED_TEXTS = ["description", "title"] as const;

export type EditedText = (typeof EDITED_TEXTS)[number];

export interface PriorityTextWrite {
  readonly id: string;
  readonly attribute: EditedText;
  readonly text: string;
  readonly expected: string;
  readonly also?: readonly string[];
  readonly made?: {
    readonly on: string;
    readonly at: number;
  };
}

const keptTextWrite = shape.record({
  also: shape.optional(shape.array(shape.string)),
  attribute: shape.oneOf(...EDITED_TEXTS),
  expected: shape.string,
  id: shape.string,
  made: shape.optional(shape.record({ at: shape.number, on: shape.string })),
  text: shape.string,
}) satisfies Shape<PriorityTextWrite>;

export function textRequest(write: PriorityTextWrite) {
  const over = write.also === undefined ? write.expected : [write.expected, ...write.also];
  return priorityPatchRequest(
    write.id,
    write.attribute === "title"
      ? { expected: { title: over }, title: write.text }
      : { description: write.text, expected: { description: over } }
  );
}

function refusedAsList(error: unknown): boolean {
  return error instanceof ApiError && error.status === 400 && error.code === "INVALID_JSON";
}

export interface MountedPage {
  readonly client: QueryClient;
  readonly takes: (write: Write<PriorityTextWrite>) => boolean;
}

export const mountedPages = new Set<MountedPage>();

export const priorityTextWrite = defineWriteKind<PriorityTextWrite>({
  claims: (client, write) =>
    [...mountedPages].some((page) => page.client === client && page.takes(write)),
  draft: (write) => write.detail.text,
  fallback: (write, refusal) => {
    if (write.also === undefined || !refusedAsList(refusal)) return undefined;
    const { also: _list, ...one } = write;
    return { detail: one, request: textRequest(one) };
  },
  kept: keptTextWrite,
  name: "priority-text",
  outdates: ({ detail: carrier }, { detail: earlier }) =>
    carrier.made !== undefined &&
    earlier.made !== undefined &&
    earlier.made.at < carrier.made.at &&
    carrier.id === earlier.id &&
    carrier.attribute === earlier.attribute &&
    (carrier.made.on === earlier.text || carrier.text === earlier.text),
  supersedes: (refused, unsent) =>
    refused.detail.id === unsent.detail.id &&
    refused.detail.attribute === unsent.detail.attribute &&
    refused.detail.text === unsent.detail.text,
});

export const newPriorityWrite = defineWriteKind<string>({
  draft: (write) => write.detail,
  kept: shape.string,
  name: "priority-new",
});
