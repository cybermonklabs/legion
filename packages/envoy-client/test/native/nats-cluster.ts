import { closeSync, openSync, readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { until } from "@legion/test-fixtures/wait";

const SERVERS = [0, 1, 2] as const;

export type ServerIndex = (typeof SERVERS)[number];

interface Member {
  readonly process: Bun.Subprocess;
  readonly url: string;
  readonly monitor: string;
}

interface Told {
  readonly status?: string;
  readonly routes?: readonly { readonly remote_name?: string }[];
  readonly meta_cluster?: {
    readonly replicas?: readonly { readonly current: boolean; readonly offline?: boolean }[];
  };
}

function freePorts(hostname: string): number[] {
  const held = SERVERS.map(() => Bun.listen({ hostname, port: 0, socket: { data() {} } }));
  const ports = held.map(({ port }) => port);
  for (const one of held) one.stop(true);
  return ports;
}

export class NatsCluster {
  readonly #directory: string;
  readonly #authorization: string;
  readonly #binary: string;
  readonly #hasStore: boolean;
  readonly #host = loopbackHost();
  readonly #routes = freePorts(this.#host).map((port) => `${this.#host}:${port}`);
  readonly #members = new Map<ServerIndex, Member>();
  readonly #journals: string[] = [];

  constructor(
    directory: string,
    authorization: string,
    { hasStore = false }: { readonly hasStore?: boolean } = {}
  ) {
    const binary = process.env.TESTNATS_SERVER_2_15_4;
    if (!binary) throw new Error("TESTNATS_SERVER_2_15_4 names no nats-server for the cluster");
    this.#directory = directory;
    this.#authorization = authorization;
    this.#binary = binary;
    this.#hasStore = hasStore;
  }

  url(index: ServerIndex): string {
    return this.#member(index).url;
  }

  async start(): Promise<void> {
    for (const index of SERVERS) if (!this.#members.has(index)) await this.startServer(index);
    if (this.#hasStore) {
      await until("each server to have its streams", async () =>
        (await this.#read("healthz", ({ status }) => status === "ok")).every(Boolean)
      );
      await until("a leader that can place a copy on each server", async () =>
        (
          await this.#read(
            "jsz",
            ({ meta_cluster: { replicas = [] } = {} }) =>
              replicas.length === SERVERS.length - 1 &&
              replicas.every(({ current, offline }) => current && !offline)
          )
        ).some(Boolean)
      );
    }
  }

  async startServer(index: ServerIndex): Promise<void> {
    const name = `server-${index}`;
    const base = path.join(this.#directory, `${name}-${this.#journals.length}`);
    const routes = this.#routes.filter((_, other) => other !== index);
    const store = path.join(this.#directory, `${name}-store`);
    writeFileSync(
      `${base}.conf`,
      `server_name: ${name}
listen: "${this.#host}:-1"
http: "${this.#host}:-1"
cluster {
  name: role-mail
  listen: "${this.#routes[index]}"
  routes: ${JSON.stringify(routes.map((route) => `nats-route://${route}`))}
}
${this.#hasStore ? `jetstream { store_dir: ${JSON.stringify(store)} }` : ""}
${this.#authorization}
`
    );
    const journal = `${base}.log`;
    this.#journals.push(journal);
    const output = openSync(journal, "w");
    const process = Bun.spawn([this.#binary, "-c", `${base}.conf`], {
      stdout: output,
      stderr: output,
    });
    closeSync(output);
    const log = () => readFileSync(journal, "utf-8");
    const bound = (what: string) =>
      until(`${name} to say "${what}"`, () => {
        if (process.exitCode !== null) throw new Error(`${name} ended at its start: ${log()}`);
        return log().match(new RegExp(`${what} (\\S+:\\d+)$`, "m"))?.[1];
      });
    this.#members.set(index, {
      process,
      url: `nats://${await bound("Listening for client connections on")}`,
      monitor: await bound("Starting http monitor on"),
    });
    await until(`${name} to have a route to each other server`, () => this.#isWhole());
  }

  async stopServer(index: ServerIndex): Promise<void> {
    const { process } = this.#member(index);
    this.#members.delete(index);
    process.kill("SIGKILL");
    await process.exited;
  }

  async stop(): Promise<void> {
    await Promise.all([...this.#members.keys()].map((index) => this.stopServer(index)));
  }

  refusals(): string[] {
    return this.#journals
      .flatMap((journal) => readFileSync(journal, "utf-8").split("\n"))
      .filter((line) => /Violation/i.test(line));
  }

  async users(index: ServerIndex): Promise<string[]> {
    const { monitor } = this.#member(index);
    const response = await fetch(`http://${monitor}/connz?auth=1&state=any`);
    const { connections } = (await response.json()) as {
      connections: { authorized_user?: string }[];
    };
    return connections.map((connection) => connection.authorized_user ?? "");
  }

  #member(index: ServerIndex): Member {
    const member = this.#members.get(index);
    if (member === undefined) throw new Error(`server-${index} does not run`);
    return member;
  }

  async #isWhole(): Promise<boolean> {
    const peers = await this.#read(
      "routez",
      ({ routes }) => new Set(routes?.map(({ remote_name }) => remote_name)).size
    );
    return peers.every((count) => count === this.#members.size - 1);
  }

  #read<T>(what: string, take: (told: Told) => T): Promise<T[]> {
    return Promise.all(
      [...this.#members.values()].map(async ({ monitor }) =>
        take((await (await fetch(`http://${monitor}/${what}`)).json()) as Told)
      )
    );
  }
}
