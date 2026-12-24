import { once } from "node:events";
import { chmodSync, lstatSync } from "node:fs";
import { createServer, type Socket } from "node:net";
import { dirname, isAbsolute } from "node:path";

export interface AdmissionStatus {
  readonly turn_running: boolean;
  readonly background_jobs: number;
  readonly earliest_wakeup: number | null;
  readonly mailbox_attached: boolean;
}

export const UNAVAILABLE = `${JSON.stringify({ error: "status_unavailable" })}\n`;

export class AdmissionGate {
  #opening: { readonly promise: Promise<void>; readonly resolve: () => void } | undefined;

  constructor(private readonly onOpen: () => void) {}

  get closed(): boolean {
    return this.#opening !== undefined;
  }

  close(): void {
    this.#opening ??= Promise.withResolvers<void>();
  }

  open(): void {
    const opening = this.#opening;
    if (opening === undefined) return;
    this.#opening = undefined;
    opening.resolve();
    this.onOpen();
  }

  async wait(signal?: AbortSignal): Promise<void> {
    while (this.#opening !== undefined && !signal?.aborted) {
      const { promise } = this.#opening;
      if (signal === undefined) {
        await promise;
        continue;
      }
      const ended = Promise.withResolvers<void>();
      const abort = () => ended.resolve();
      signal.addEventListener("abort", abort, { once: true });
      try {
        await Promise.race([promise, ended.promise]);
      } finally {
        signal.removeEventListener("abort", abort);
      }
    }
  }
}

interface AdmissionLifecycle {
  readonly park: () => Promise<void>;
  readonly beforeOpen: () => Promise<void>;
  readonly beforeClose?: () => Promise<void>;
  readonly readStatus?: () => Promise<AdmissionStatus | undefined>;
}

export async function serveAdmissionSocket(
  path: string,
  admission: AdmissionGate,
  status: () => AdmissionStatus | undefined,
  onError: (error: unknown) => void,
  lifecycle?: AdmissionLifecycle
): Promise<() => void> {
  if (!isAbsolute(path)) throw new Error("the admission socket path must be absolute");
  const directory = lstatSync(dirname(path));
  if (!directory.isDirectory() || (directory.mode & 0o077) !== 0) {
    throw new Error("the admission socket requires a private directory");
  }
  const clients = new Set<Socket>();
  let commandTail = Promise.resolve();
  const server = createServer((socket) => {
    clients.add(socket);
    socket.once("close", () => clients.delete(socket));
    socket.on("error", () => socket.destroy());
    socket.setTimeout(5_000, () => socket.destroy());
    socket.setEncoding("utf8");
    let line = "";
    socket.on("data", (chunk: string) => {
      line += chunk;
      if (line.length > 7) {
        socket.destroy();
        return;
      }
      if (!line.includes("\n")) return;
      socket.removeAllListeners("data");
      const close = line === "close\n";
      const open = line === "open\n";
      const park = line === "park\n" && lifecycle !== undefined;
      if (!close && !open && !park && line !== "status\n") {
        socket.end();
        return;
      }
      const answer = async (): Promise<void> => {
        if (socket.destroyed) return;
        if (close && lifecycle?.beforeClose !== undefined) {
          admission.close();
          await lifecycle.beforeClose();
        }
        if (park) {
          const work = lifecycle.readStatus === undefined ? status() : await lifecycle.readStatus();
          if (!admission.closed || work === undefined || work.turn_running) {
            socket.end();
            return;
          }
          await lifecycle.park();
        }
        if (open) {
          await lifecycle?.beforeOpen();
          admission.open();
        }
        const snapshot = lifecycle?.readStatus === undefined ? status() : await lifecycle.readStatus();
        if (snapshot === undefined) {
          socket.end(UNAVAILABLE);
          return;
        }
        if (close) admission.close();
        socket.end(`${JSON.stringify(snapshot)}\n`);
      };
      const failed = (error: unknown): void => {
        onError(error);
        socket.end();
      };
      if (lifecycle === undefined) {
        void answer().catch(failed);
      } else {
        // An open after a lost park reply must wait for the release already in progress.
        commandTail = commandTail.then(answer).catch(failed);
      }
    });
  });
  const listening = once(server, "listening");
  server.listen(path);
  await listening;
  const stop = () => {
    server.close();
    for (const socket of clients) socket.destroy();
  };
  server.on("error", onError);
  try {
    chmodSync(path, 0o600);
  } catch (error) {
    stop();
    throw error;
  }
  return stop;
}
