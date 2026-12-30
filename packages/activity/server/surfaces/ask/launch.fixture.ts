import { appendFileSync, existsSync } from "node:fs";

export type AskSpawnControl = {
  receipt: string;
  gate?: string;
  executable?: string;
  failWorker?: boolean;
};

export function controlAskSpawn({ receipt, gate, executable }: AskSpawnControl) {
  const spawn = Bun.spawn;
  const delay = new Int32Array(new SharedArrayBuffer(4));
  Bun.spawn = new Proxy(spawn, {
    apply(target, receiver, args) {
      const command = Array.isArray(args[0]) ? args[0] : args[0].cmd;
      const mode = command.indexOf("--surface");
      if (mode === -1 || command[mode + 1] !== "ask") {
        return Reflect.apply(target, receiver, args);
      }
      const started = Date.now();
      appendFileSync(`${receipt}.entered`, "\n");
      if (gate === undefined) {
        Atomics.wait(delay, 0, 0, 350);
      } else {
        const deadline = performance.now() + 10_000;
        while (!existsSync(gate)) {
          if (performance.now() >= deadline) throw new Error("Ask spawn gate never opened");
          Atomics.wait(delay, 0, 0, 10);
        }
      }
      try {
        const child = executable
          ? Reflect.apply(target, receiver, [
              { ...args[0], cmd: [executable, ...command.slice(1)] },
            ])
          : Reflect.apply(target, receiver, args);
        appendFileSync(
          receipt,
          `${JSON.stringify({ started, returned: Date.now(), pid: child.pid })}\n`
        );
        return child;
      } catch (cause) {
        const code = cause instanceof Error && "code" in cause ? cause.code : null;
        appendFileSync(receipt, `${JSON.stringify({ code })}\n`);
        throw cause;
      }
    },
  });
  return () => {
    Bun.spawn = spawn;
  };
}

if (process.env.ACTIVITY_FIXTURE_ASK_SPAWN_CONTROL) {
  const control: AskSpawnControl = JSON.parse(process.env.ACTIVITY_FIXTURE_ASK_SPAWN_CONTROL);
  if (control.failWorker) throw new Error("Fixture launcher startup failed");
  controlAskSpawn(control);
}
