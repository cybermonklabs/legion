import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { settled, until } from "@legion/test-fixtures/wait";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const SESSION = "session-meaning-check-live";
const PROJECT = "MEANS";
const ROW_GUARD_MS = 60_000;

const EARLIER = "Customers receive duplicate invoices";
const SAME_IN_OTHER_WORDS = "Billing charges twice for one purchase";
const SAME_AS_A_QUESTION = "Should billing charge a card again after a timeout?";
const MEANING_HEADER = "Related items (searched by meaning and keywords):";

const DIMENSION = 1536;

interface EmbedRequest {
  readonly input_type: string;
  readonly texts: readonly string[];
}

function vectorOf(text: string): number[] {
  const vector = new Array<number>(DIMENSION).fill(0);
  vector[/invoice|billing/i.test(text) ? 0 : 1] = 1;
  return vector;
}

class HeldModel {
  #cut = Promise.withResolvers<void>();
  #never = false;

  readonly #server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request) => {
      const { input_type, texts } = (await request.json()) as EmbedRequest;
      if (input_type === "search_query") {
        request.signal.addEventListener("abort", () => this.#cut.resolve(), { once: true });
        await this.#cut.promise;
        if (this.#never) await new Promise<void>((end) => request.signal.addEventListener("abort", () => end(), { once: true }));
      }
      return Response.json({ embeddings: { float: texts.map(vectorOf) } });
    },
  });

  readonly url = `http://127.0.0.1:${this.#server.port}`;

  holdUntilARequestIsCut(): Promise<void> {
    this.#never = false;
    this.#cut = Promise.withResolvers<void>();
    return this.#cut.promise;
  }

  neverAnswer(): void {
    this.#never = true;
  }

  answerAtOnce(): void {
    this.#never = false;
    this.#cut.resolve();
  }

  async stop(): Promise<void> {
    await this.#server.stop(true);
  }
}

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "the related-item check of a write whose search by meaning ran out of time, on a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    let model: HeldModel;
    let earlier: string;

    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "To be written.\n",
      directories,
    });

    async function untilEmbedded(text: string): Promise<void> {
      await until(`Dispatch embeds "${text}"`, async () => {
        const rows = await stack?.readDatabase<unknown[]>(
          (database) =>
            database`select 1 from embeddings
              where strpos(text_snapshot, ${text}) > 0 and embedding is not null`
        );
        return rows !== undefined && rows.length > 0;
      });
    }

    async function whileTheModelIsSlow(
      command: string,
      args: readonly string[]
    ): Promise<readonly string[]> {
      const cut = model.holdUntilARequestIsCut();
      const { code, stdout, stderr } = await runAs(SESSION, command, args);
      expect({ code, stderr }, stdout).toEqual({ code: 0, stderr: "" });
      await settled("Dispatch gives up on the model within the write", cut);
      return stdout.trimEnd().split("\n");
    }

    beforeAll(async () => {
      useRowGuard(600_000);
      model = new HeldModel();
      model.answerAtOnce();
      stack = await startDispatchStack({
        work: directories.stack,
        env: {
          AWS_ENDPOINT_URL_BEDROCK_RUNTIME: model.url,
          AWS_REGION: "us-east-1",
          AWS_ACCESS_KEY_ID: "stand-in",
          AWS_SECRET_ACCESS_KEY: "stand-in",
          AWS_EC2_METADATA_DISABLED: "true",
        },
      });
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
      earlier = (await createIssue(PROJECT, EARLIER)).key;
      await untilEmbedded(EARLIER);
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
      await model?.stop();
    }, 60_000);

    test("use", async () => {
      useRowGuard(110_000);
      const out = `${directories.state}/built`;
      const built = Bun.spawnSync(["bun", "build", `${import.meta.dir}/../../bin/dispatch.ts`, "--outfile", `${out}/dispatch.js`, "--target", "bun", "--format", "esm"]);
      console.log(`USE build exit ${built.exitCode} ${built.stderr.toString().slice(0, 300)}`);
      const show = async (label: string, args: readonly string[], killOnFirstLine = false): Promise<string> => {
        const started = performance.now();
        const child = Bun.spawn([process.execPath, `${out}/dispatch.js`, ...args], {
          env: { PATH: process.env.PATH, HOME: directories.state, DISPATCH_STATE_DIR: directories.state, DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: SESSION, DISPATCH_URL: stack?.url, DISPATCH_TOKEN: stack?.token },
          stdout: "pipe", stderr: "pipe",
        });
        let text = ""; let first = 0;
        const decoder = new TextDecoder();
        for await (const chunk of child.stdout) {
          if (first === 0) { first = performance.now() - started; if (killOnFirstLine) child.kill("SIGKILL"); }
          text += decoder.decode(chunk);
        }
        const code = await child.exited;
        const stderr = await new Response(child.stderr).text();
        console.log(`USE == ${label}\nUSE $ dispatch ${args.map((a) => (/[ :\n]/.test(a) ? JSON.stringify(a) : a)).join(" ")}\n${text.trimEnd().split("\n").map((l) => `USE   ${l}`).join("\n")}\nUSE exit ${code} signal ${child.signalCode} first line ${Math.round(first)} ms, end ${Math.round(performance.now() - started)} ms${stderr === "" ? "" : ` stderr ${stderr}`}`);
        return text;
      };
      const issue = (title: string) => ["issue", "--project", PROJECT, "--title", title];
      model.answerAtOnce();
      await show("the model answers at once", issue("Billing charges twice when a card is slow"));
      model.holdUntilARequestIsCut();
      const made = await show("the model is slow within the write", issue(SAME_IN_OTHER_WORDS));
      const key = /^Created (MEANS-\d+): /.exec(made)?.[1] ?? "";
      await untilEmbedded(SAME_IN_OTHER_WORDS);
      model.holdUntilARequestIsCut();
      await show("a question on that issue", ["ask", "--issue", key, "--question", SAME_AS_A_QUESTION]);
      model.neverAnswer();
      await show("the model never answers", issue("Billing takes the money again"));
      model.neverAnswer();
      await show("the command is killed at its first line", issue("Billing doubles a payment"), true);
      await show("the killed command's issue is there", ["search", "--project", PROJECT, "--query", "doubles payment"]);
      await show("wrong input: no such project", ["issue", "--project", "NOPE", "--title", SAME_IN_OTHER_WORDS]);
      await show("wrong input: no title", ["issue", "--project", PROJECT]);
      model.answerAtOnce();
      expect("the output above is printed because this row fails").toBe("");
    }, 110_000);
  }
);
