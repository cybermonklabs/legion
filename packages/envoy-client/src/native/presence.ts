import { utf8Bytes } from "@legion/contracts";
import {
  ENVOY_PRESENCE_LIMITS,
  type EnvoyPresence,
  type EnvoyTmuxPlace,
  encodeEnvoyPresence,
} from "@legion/contracts/envoy-native";

const PLAIN: EnvoyPresence = {
  protocol: 1,
  session_id: "x",
  client_instance_id: "x",
  instance_missing: false,
  plugin: "",
  plugin_version: "",
  machine_id: "",
  host: "",
  dir: "",
  title: "",
  capabilities: [],
};

const PLAIN_PLACE: EnvoyTmuxPlace = {
  socket: "x",
  server_pid: "x",
  session_name: "x",
  window_id: "x",
  window_index: 0,
  window_name: "",
  pane_id: "x",
  pane_index: 0,
  zoomed: false,
};

export type FittedPresence = { readonly presence: EnvoyPresence } | { readonly unfit: string };

/** Reads the host's presence so that what only describes the session does not cost it its presence:
 * a title is made to fit, and a tmux place that does not fit is left out. Another field that does
 * not fit is named, since a directory that is cut names another one. The log gets one line for
 * each text that does not fit, with the field and its length and never the text. */
export function fittingPresence(
  read: () => EnvoyPresence,
  log: (level: "warn" | "error", text: string) => void
): () => FittedPresence {
  const told = new Map<string, string>();
  const tell = (level: "warn" | "error", field: string, value: unknown, then: string) => {
    const text = typeof value === "string" ? value : String(JSON.stringify(value));
    if (told.get(field) === text) return;
    told.set(field, text);
    log(level, `${field} (${utf8Bytes(text)} bytes) does not fit the session's presence: ${then}`);
  };
  return () => {
    const { tmux_place, ...given } = read();
    const presence: EnvoyPresence = { ...given, title: fittedTitle(given.title) };
    if (presence.title !== given.title) tell("warn", "title", given.title, "it goes changed");
    const unfit = unfitKey(presence, PLAIN, fits);
    if (unfit !== undefined) {
      tell("error", unfit, Reflect.get(presence, unfit), "the session is not present");
      return { unfit };
    }
    if (tmux_place === undefined) return { presence };
    const key = unfitKey(tmux_place, PLAIN_PLACE, (place) => fits({ ...PLAIN, tmux_place: place }));
    if (key === undefined) return { presence: { ...presence, tmux_place } };
    tell("warn", `tmux_place.${key}`, Reflect.get(tmux_place, key), "the place is left out");
    return { presence };
  };
}

function fittedTitle(title: string): string {
  const text = title.replace(/\p{Cc}/gu, " ").replace(/\p{Cs}/gu, "\ufffd");
  const { read } = new TextEncoder().encodeInto(text, new Uint8Array(ENVOY_PRESENCE_LIMITS.title));
  return text.slice(0, read);
}

function fits(presence: EnvoyPresence): boolean {
  try {
    encodeEnvoyPresence(presence);
    return true;
  } catch {
    return false;
  }
}

function unfitKey<T extends object>(
  given: T,
  plain: T,
  fit: (value: T) => boolean
): string | undefined {
  if (fit(given)) return undefined;
  const isUnfit = (key: string) => !fit({ ...plain, [key]: Reflect.get(given, key) });
  return Object.keys(given).find(isUnfit) ?? "presence";
}
