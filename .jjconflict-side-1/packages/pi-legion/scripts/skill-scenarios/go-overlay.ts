/**
 * The overlay file through which the rig runs a Go program of its own inside a checkout's Go module,
 * the one place that module's internal packages can be imported from (`go -overlay`):
 * daemon-pane.ts's `go run` of daemon-pane.go and `go test -c` of it with daemon-pane_test.go in
 * the daemon module, and dispatch-blocks.ts's `go build` of dispatch-blocks.go and the files it
 * adds to Dispatch's packages in the envoy module.
 */
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";

/**
 * What `run` answers, given the path of an overlay file that puts each file of `replace` (keyed
 * by the path it takes in a module) at that path, written in `directory`, else in a temporary
 * directory of its own. The file, or that directory, goes once `run` returns or throws.
 */
export function withGoOverlay<T>(
  replace: Readonly<Record<string, string>>,
  run: (overlay: string) => T,
  directory?: string
): T {
  const scratch = directory ?? mkdtempSync(path.join(os.tmpdir(), "go-overlay-"));
  const overlay = path.join(scratch, "overlay.json");
  try {
    writeFileSync(overlay, JSON.stringify({ Replace: replace }));
    return run(overlay);
  } finally {
    rmSync(directory === undefined ? scratch : overlay, { recursive: true, force: true });
  }
}
