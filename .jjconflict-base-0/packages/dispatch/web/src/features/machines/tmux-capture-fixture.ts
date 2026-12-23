import type { TmuxLayoutPane } from "./tmux-layout";

/**
 * A recorded capture's layout: `list-windows -F` prints one line a window, and the layout is that
 * line without its newline, as `readTmuxPlace` (`packages/envoy-client`) takes the line
 * `display-message` prints.
 */
export function capturedLayout(capture: { readonly layout: { readonly stdout: string } }): string {
  return capture.layout.stdout.replace(/\n$/, "");
}

/** One line of a recorded `list-panes` geometry answer: the pane's index and its box. */
interface CapturedPane {
  readonly paneIndex: number;
  readonly cell: TmuxLayoutPane;
}

/**
 * The panes of a recorded `pane_geometry` answer, in the order `list-panes` printed them. Each
 * line is the pane's id, index, width, height, left and top, and the captured lines hold `_`
 * where the format holds a tab.
 */
export function capturedPanes(capture: {
  readonly pane_geometry: { readonly stdout: string };
}): CapturedPane[] {
  return capture.pane_geometry.stdout
    .trimEnd()
    .split("\n")
    .map((line) => {
      const [paneId, paneIndex, width, height, x, y] = line.split("_");
      return {
        cell: {
          height: Number(height),
          kind: "pane",
          paneId,
          width: Number(width),
          x: Number(x),
          y: Number(y),
        },
        paneIndex: Number(paneIndex),
      };
    });
}
