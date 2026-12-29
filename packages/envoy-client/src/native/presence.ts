import { utf8Bytes } from "@legion/contracts";
import {
  ENVOY_CAPABILITY_PATTERN,
  ENVOY_PRESENCE_LIMITS,
  type EnvoyPresence,
  type EnvoyTmuxPlace,
  encodeEnvoyPresence,
  isNativeSessionId,
} from "@legion/contracts/envoy-native";

export type FittedPresence = { readonly presence: EnvoyPresence } | { readonly unfit: string };

export function fittingPresence(
  read: () => EnvoyPresence,
  log: (level: "warn" | "error", text: string) => void
): () => FittedPresence {
  const told = new Map<string, unknown>();
  const tell = (field: string, value: unknown, bytes: number) => {
    if (told.get(field) === value) return;
    told.set(field, value);
    log("warn", `${field} (${bytes} bytes) was fitted to the session's presence`);
  };
  const text = (field: string, value: string, most: number): string => {
    const plain = value.replace(/\p{Cc}/gu, " ").replace(/\p{Cs}/gu, "\ufffd");
    let fitted = plain;
    if (utf8Bytes(plain) > most) {
      const { read } = new TextEncoder().encodeInto(plain, new Uint8Array(most));
      fitted = plain.slice(0, read);
    }
    if (fitted !== value) tell(field, value, utf8Bytes(value));
    return fitted;
  };
  const place = (given: EnvoyTmuxPlace): EnvoyTmuxPlace => {
    const name = (field: string, value: string) =>
      text(`tmux_place.${field}`, value, ENVOY_PRESENCE_LIMITS.tmux_name);
    return {
      ...given,
      socket: name("socket", given.socket),
      server_pid: name("server_pid", given.server_pid),
      session_name: name("session_name", given.session_name),
      window_id: name("window_id", given.window_id),
      window_name: name("window_name", given.window_name),
      pane_id: name("pane_id", given.pane_id),
      ...(given.layout === undefined
        ? {}
        : { layout: text("tmux_place.layout", given.layout, ENVOY_PRESENCE_LIMITS.tmux_layout) }),
    };
  };
  return () => {
    const given = read();
    const limits = ENVOY_PRESENCE_LIMITS;
    const capabilities = given.capabilities
      .filter((word) => word.length <= limits.capability && ENVOY_CAPABILITY_PATTERN.test(word))
      .slice(0, limits.capabilities);
    if (capabilities.length !== given.capabilities.length)
      tell("capabilities", given.capabilities, utf8Bytes(JSON.stringify(given.capabilities)));
    const presence: EnvoyPresence = {
      ...given,
      plugin: text("plugin", given.plugin, limits.plugin),
      plugin_version: text("plugin_version", given.plugin_version, limits.plugin_version),
      machine_id: text("machine_id", given.machine_id, limits.machine_id),
      host: text("host", given.host, limits.host),
      ...(given.machine_label === undefined
        ? {}
        : { machine_label: text("machine_label", given.machine_label, limits.machine_label) }),
      dir: text("dir", given.dir, limits.dir),
      title: text("title", given.title, limits.title),
      capabilities,
      ...(given.tmux_place === undefined ? {} : { tmux_place: place(given.tmux_place) }),
    };
    if (!isNativeSessionId(given.session_id)) return { unfit: "session_id" };
    if (!fits({ ...presence, tmux_place: undefined })) return { unfit: "client_instance_id" };
    if (!fits(presence)) {
      tell("tmux_place", given.tmux_place, utf8Bytes(JSON.stringify(given.tmux_place)));
      const { tmux_place: _place, ...withoutPlace } = presence;
      return { presence: withoutPlace };
    }
    return { presence };
  };
}

function fits(presence: EnvoyPresence): boolean {
  try {
    encodeEnvoyPresence(presence);
    return true;
  } catch {
    return false;
  }
}
