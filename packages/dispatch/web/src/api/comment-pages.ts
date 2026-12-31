import { everyRowOf } from "./list-pages";
import type { CommentWithTrees } from "./types";

export const everyComment = everyRowOf<CommentWithTrees>({
  keyOf: ({ id }) => id,
  meets: (last, first) => last.id === first.id,
  noun: "comments",
  pageRows: 200,
  totalsMustHold: false,
});
