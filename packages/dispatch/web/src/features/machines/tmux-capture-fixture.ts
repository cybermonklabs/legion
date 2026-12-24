import type { TmuxLayoutPane } from "./tmux-layout";

export function capturedLayout(capture: { readonly layout: { readonly stdout: string } }): string {
  return capture.layout.stdout.replace(/\n$/, "");
}

interface CapturedPane {
  readonly paneIndex: number;
  readonly cell: TmuxLayoutPane;
}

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
