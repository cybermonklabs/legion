import { api, apiErrorCodeIn } from "../../api/client";
import { defineWriteKind } from "../writes/write-store";
import type { CommentAction, CommentActionInput } from "./useCommentActionQueue";

export const decidedRefusals: ReadonlySet<string> = new Set(["ALREADY_ACTIONED"]);

const ACTIONS: ReadonlySet<unknown> = new Set<CommentAction>([
  "accept",
  "reject",
  "reopen",
  "resolve",
]);

export const commentActionWrite = {
  detail: ({ kind }: CommentActionInput) => kind,
  kind: defineWriteKind<CommentAction>({
    kept: (value): value is CommentAction => ACTIONS.has(value),
    name: "comment-action",
    resume: (action, request) =>
      request === null
        ? undefined
        : async (bounds) => {
            try {
              return await api.send(request, bounds);
            } catch (error) {
              if (action === "resolve" && apiErrorCodeIn(error, decidedRefusals)) return undefined;
              throw error;
            }
          },
  }),
} as const;
