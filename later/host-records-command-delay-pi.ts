import { randomUUID } from "node:crypto";
import { rowText } from "./host-records-runtime";
import { delayedCommand, type CommandDelay } from "./host-records-command-delay";
import { openDispatchGate } from "./host-records-dispatch-gate";
import type { PiScenarios } from "./host-records-pi-scenarios";
export type PiCommandDelay = Exclude<CommandDelay, "turn">;

export async function piDelayedCommand(scenarios: PiScenarios, dir: string, kind: PiCommandDelay): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.pi(dir, kind === "store" ? { storage: "sql" } : {});
  const gate = await openDispatchGate(scenarios.rig, scenarios.selection.placement, dir);
  host.reachDispatchBy(gate);
  const watch = relay.watchTurns(host.id);
  await host.start();
  try {
    await delayedCommand({
      relay,
      id: host.id,
      dir,
      marks: [randomUUID(), randomUUID()],
      command: (mark) => scenarios.door.command(mark),
      ran: (mark) => scenarios.door.ran(mark),
      rows: async (mark) => (await scenarios.rows(host, mark)).map(rowText),
      returnsOutput: true,
      holdAcceptance: (held) => gate.become(held ? "answers-accepts-late" : "open"),
      works: async () => {
        const { busy } = await scenarios.busyTurn(host);
        return () => {
          gate.become("open");
          model.release(busy);
        };
      },
      restart: (between) => scenarios.restart(host, between),
      silence: () => host.holdDatabase(),
      capture: (label) => host.capture(label),
    }, kind);
  } finally {
    watch();
    gate.close();
  }
}
