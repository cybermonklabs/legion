import { TMUX_LAYOUT_MAX, type TmuxPlace } from "@legion/contracts";

import { type ExecFn, TMUX_PANE_LOOKUP_MS, tryExec } from "./dispatch-cwd";
import { isAncestor } from "./process-ancestry";
import { tmuxServer } from "./tmux-server";

export type { TmuxPlace } from "@legion/contracts";

export type TmuxPlaceReading =
  | { readonly kind: "place"; readonly place: TmuxPlace }
  | { readonly kind: "refused" }
  | { readonly kind: "timedOut" };

const PLACE_FORMAT = [
  "#{session_name}",
  "#{window_id}",
  "#{window_index}",
  "#{window_name}",
  "#{pane_id}",
  "#{pane_index}",
  "#{pid}",
  "#{pane_pid}",
  "#{window_layout}",
  "#{window_zoomed_flag}",
].join("\t");

const PLACE_FIELDS = 10;

type TmuxEnvironment = {
  readonly TMUX?: string;
  readonly TMUX_PANE?: string;
} & Record<string, string | undefined>;

function tmuxIndex(value: string): number | undefined {
  return /^\d+$/.test(value) ? Number(value) : undefined;
}

export async function readTmuxPlace(env: TmuxEnvironment, exec: ExecFn): Promise<TmuxPlaceReading> {
  const { serverPid, socket } = tmuxServer(env.TMUX);
  const pane = env.TMUX_PANE?.trim() ?? "";
  if (socket === "" || serverPid === "" || pane === "") return { kind: "refused" };

  const answer = await tryExec(
    exec,
    "tmux",
    ["-u", "-S", socket, "display-message", "-p", "-t", pane, PLACE_FORMAT],
    "/",
    TMUX_PANE_LOOKUP_MS
  );
  if (!answer.ok) return answer.failure === "timedOut" ? { kind: "timedOut" } : { kind: "refused" };

  const fields = answer.stdout.replace(/\r?\n$/, "").split("\t");
  if (fields.length !== PLACE_FIELDS) return { kind: "refused" };
  const [
    sessionName = "",
    windowId = "",
    windowIndex = "",
    windowName = "",
    paneId = "",
    paneIndex = "",
    pid = "",
    panePid = "",
    layout = "",
    zoomedFlag = "",
  ] = fields;
  if (pid !== serverPid || paneId === "" || !isAncestor(panePid)) return { kind: "refused" };
  const window = tmuxIndex(windowIndex);
  const index = tmuxIndex(paneIndex);
  if (window === undefined || index === undefined) return { kind: "refused" };

  return {
    kind: "place",
    place: {
      socket,
      server_pid: serverPid,
      session_name: sessionName,
      window_id: windowId,
      window_index: window,
      window_name: windowName,
      pane_id: paneId,
      pane_index: index,
      ...(layout.length > TMUX_LAYOUT_MAX ? {} : { layout }),
      zoomed: zoomedFlag === "1",
    },
  };
}
