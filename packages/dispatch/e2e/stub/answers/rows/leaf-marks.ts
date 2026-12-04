/** Row entry list for `e2e/leaf-marks.stub.e2e.ts` (`rows/past-version.ts`). */
import type { RowSpec } from "../types";
import { pastVersionRow } from "./past-version";

export const leafMarksRows: readonly RowSpec[] = [
  pastVersionRow({
    file: "leaf-marks.stub.e2e.ts",
    title:
      "no mark reaches an inline leaf in a past version of the spec, and a declaration is raw HTML @pr",
    family: "leaf-marks",
  }),
];
