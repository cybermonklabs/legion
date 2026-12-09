/**
 * Runs of pictures a text holds (dispatch://INFRA-6935, content REC-19 and O2), as the tests of
 * every surface that lays them out read them: the Markdown of a run, and the runs a drawn element
 * lays side by side.
 */

/** Markdown of a run: one stored picture of `CORE-1` for each of `names`, `<name>.png`, one under
 *  the other in their source, joined by `join`, a hard line break unless the caller gives its
 *  own. */
export function pictureRun(names: readonly string[], join = "  \n"): string {
  return names
    .map((name) => `![${name}.png](dispatch://CORE-1/artifact/${name}-png@v1)`)
    .join(join);
}

/** Each run of pictures `root` lays side by side, as the captions of its pictures in order; none
 *  where there is no `root`. */
export function runsIn(root: Element | null): string[][] {
  return Array.from(root?.querySelectorAll("[data-picture-run]") ?? [], (run) =>
    Array.from(run.children, (picture) => picture.getAttribute("data-picture-caption") ?? "")
  );
}
