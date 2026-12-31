import { closeSync, openSync, readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { until } from "@legion/test-fixtures/wait";

const SERVERS = [0, 1, 2] as const;

export type ServerIndex = (typeof SERVERS)[number];

interface Member {
  readonly process: Bun.Subprocess;
  readonly url: string;
  readonly route: string;
  readonly monitor: string;
}

export class NatsCluster {
  readonly #directory: string;
  readonly #authorization: string;
  readonly #binary: string;
  readonly #host = loopbackHost();
  readonly #members = new Map<ServerIndex, Member>();
  readonly #journals: string[] = [];

  constructor(directory: string, authorization: string) {
    const binary = process.env.TESTNATS_SERVER_2_15_4;
    if (!binary) throw new Error("TESTNATS_SERVER_2_15_4 names no nats-server for the cluster");
    this.#directory = directory;
    this.#authorization = authorization;
    this.#binary = binary;
  }

  url(index: ServerIndex): string {
    return this.#member(index).url;
  }

  async start(): Promise<void> {
    for (const index of SERVERS) await this.startServer(index);
  }

  async startServer(index: ServerIndex): Promise<void> {
    const name = `server-${index}`;
    const base = path.join(this.#directory, `${name}-${this.#journals.length}`);
    const routes = [...this.#members.values()].map(({ route }) => route);
    writeFileSync(
      `${base}.conf`,
      `server_name: ${name}
listen: "${this.#host}:-1"
http: "${this.#host}:-1"
cluster {
  name: role-mail
  listen: "${this.#host}:-1"
  routes: ${JSON.stringify(routes)}
}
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
      route: `nats-route://${await bound("Listening for route connections on")}`,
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
    const peers = await Promise.all(
      [...this.#members.values()].map(async ({ monitor }) => {
        const response = await fetch(`http://${monitor}/routez`);
        const { routes } = (await response.json()) as { routes?: { remote_name?: string }[] };
        return new Set(routes?.map(({ remote_name }) => remote_name)).size;
      })
    );
    return peers.every((count) => count === this.#members.size - 1);
  }
}
