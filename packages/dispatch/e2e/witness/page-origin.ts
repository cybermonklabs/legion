import type { DispatchProcess } from "../harness-processes";

/** Where a witness page's assets come from: `pageFrom`, else the process its socket and API
 *  reach. Where b serves the previous release (`previousOnB`), no requirement covers what that
 *  release's dashboard shows or does, so no witness page loads from b: a cross-build run of the
 *  witness loads every page from a. */
export function pageOrigin(
  process: DispatchProcess,
  pageFrom: DispatchProcess | undefined,
  previousOnB: boolean
): DispatchProcess {
  const origin = pageFrom ?? process;
  if (previousOnB && origin === "b") {
    throw new Error(
      `a page whose socket is on ${process} would load the previous release's dashboard from b; ` +
        "a cross-build run of the witness loads every page from a"
    );
  }
  return origin;
}
