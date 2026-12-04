/** Row entry list for `e2e/indented-code-whitespace-lines.stub.e2e.ts` (`rows/past-version.ts`). */
import type { RowSpec } from "../types";
import { pastVersionRow } from "./past-version";

export const indentedCodeWhitespaceLinesRows: readonly RowSpec[] = [
  pastVersionRow({
    file: "indented-code-whitespace-lines.stub.e2e.ts",
    title:
      "an indented code block's trailing whitespace lines stay in the block and spread nothing in a past version of the spec @pr",
    family: "indented-code-whitespace-lines",
  }),
];
