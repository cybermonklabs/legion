/** State of `e2e/strikethrough.stub.e2e.ts`: tilde runs of different lengths in the first version
 *  of a spec (`states/past-version.ts`). */
import { pastVersionState } from "./past-version";

export const strikethroughState = pastVersionState({
  id: "strikethrough",
  corpus: "strikethrough-run-lengths",
  title: "Tilde runs",
  session: "e2e-strikethrough",
  specId: "25b6cb86-7bb5-4925-aaa9-0de0067f07d6",
});
