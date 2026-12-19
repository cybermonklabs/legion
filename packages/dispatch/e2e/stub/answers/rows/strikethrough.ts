/** Row entry list for `e2e/strikethrough.stub.e2e.ts` (`rows/past-version.ts`). */
import type { RowSpec } from "../types";
import { pastVersionRow } from "./past-version";

export const strikethroughRows: readonly RowSpec[] = [
  pastVersionRow({
    file: "strikethrough.stub.e2e.ts",
    title:
      "tilde runs of different lengths stay text in a past version of the spec, and a run after an escaped tilde strikes @pr",
    family: "strikethrough",
  }),
];
