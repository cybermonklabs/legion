import { expect, test } from "bun:test";
import {
  decodeEnvoyPresence,
  type EnvoyPresence,
  encodeEnvoyPresence,
} from "@legion/contracts/envoy-native";
import { fittingPresence } from "../native/presence";

export const PRESENCE: EnvoyPresence = {
  protocol: 1,
  session_id: "01a2a80a-e8ad-7241-9081-1218b905fe00",
  client_instance_id: "process-1",
  instance_missing: false,
  plugin: "test",
  plugin_version: "1.0.0",
  machine_id: "machine",
  host: "host",
  dir: "/",
  title: "a session",
  capabilities: ["ordinary"],
};

for (const [field, text, wanted] of [
  ["dir", "/secret\n\u001b[31m\ud800", "/secret  [31m�"],
  ["title", "secret\n\u001b[31m\ud800", "secret  [31m�"],
  ["title", "😀".repeat(257), "😀".repeat(256)],
  ["dir", `/${"é".repeat(2048)}`, `/${"é".repeat(2047)}`],
] as const) {
  test(`P15: ${field} fits whole characters without logging its text (${text.length})`, () => {
    const lines: string[] = [];
    const read = fittingPresence(
      () => ({ ...PRESENCE, [field]: text }),
      (_, line) => lines.push(line)
    );
    const fitted = read();
    expect("presence" in fitted).toBe(true);
    if (!("presence" in fitted)) throw new Error(fitted.unfit);
    expect(decodeEnvoyPresence(encodeEnvoyPresence(fitted.presence))[field]).toBe(wanted);
    read();
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain(field);
    expect(lines[0]).toContain("bytes");
    expect(lines[0]).not.toContain(text);
  });
}

test("P15: each tmux text fits without dropping the place", () => {
  const lines: string[] = [];
  const fitted = fittingPresence(
    () => ({
      ...PRESENCE,
      tmux_place: {
        socket: "/tmp/tmux\n",
        server_pid: "1",
        session_name: "s",
        window_id: "@1",
        window_index: 0,
        window_name: "😀".repeat(65),
        pane_id: "%1",
        pane_index: 0,
        layout: "x\ud800",
        zoomed: false,
      },
    }),
    (_, line) => lines.push(line)
  )();
  if (!("presence" in fitted)) throw new Error(fitted.unfit);
  expect(decodeEnvoyPresence(encodeEnvoyPresence(fitted.presence)).tmux_place).toMatchObject({
    socket: "/tmp/tmux ",
    window_name: "😀".repeat(64),
    layout: "x�",
  });
  expect(lines).toHaveLength(3);
});

test("P15: a list and a place made anew for each heartbeat are logged once", () => {
  const lines: string[] = [];
  const read = fittingPresence(
    () => ({
      ...PRESENCE,
      capabilities: ["ordinary", "not a word"],
      tmux_place: {
        socket: "/tmp/tmux",
        server_pid: "1",
        session_name: "s",
        window_id: "@1",
        window_index: -1,
        window_name: "w",
        pane_id: "%1",
        pane_index: 0,
        zoomed: false,
      },
    }),
    (_, line) => lines.push(line.split(" ")[0] ?? "")
  );
  read();
  read();
  expect(lines).toEqual(["capabilities", "tmux_place"]);
});

for (const field of ["session_id", "client_instance_id"] as const) {
  test(`P15: invalid ${field} names the field that prevents presence`, () => {
    const value = field === "session_id" ? "bad.session" : "x".repeat(1025);
    expect(
      fittingPresence(
        () => ({ ...PRESENCE, [field]: value }),
        () => {}
      )()
    ).toEqual({ unfit: field });
  });
}
