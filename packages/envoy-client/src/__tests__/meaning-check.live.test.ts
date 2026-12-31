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

  readonly #server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request) => {
      const { input_type, texts } = (await request.json()) as EmbedRequest;
      if (input_type === "search_query") {
        request.signal.addEventListener("abort", () => this.#cut.resolve(), { once: true });
        await this.#cut.promise;
      }
      return Response.json({ embeddings: { float: texts.map(vectorOf) } });
    },
  });

  readonly url = `http://127.0.0.1:${this.#server.port}`;

  holdUntilARequestIsCut(): Promise<void> {
    this.#cut = Promise.withResolvers<void>();
    return this.#cut.promise;
  }

  answerAtOnce(): void {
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

    test(
      "a new issue lists the earlier issue that says the same in other words",
      async () => {
        useRowGuard(ROW_GUARD_MS);
        const lines = await whileTheModelIsSlow("issue", [
          "--project",
          PROJECT,
          "--title",
          SAME_IN_OTHER_WORDS,
        ]);

        const created = /^Created (MEANS-\d+): /.exec(lines[0] ?? "")?.[1];
        expect(created, lines.join("\n")).toBeDefined();
        expect(lines[1]).toBe(MEANING_HEADER);
        expect(lines[2]).toStartWith(`- ${earlier} [in_progress] ${EARLIER} → `);
        expect(lines.slice(1).join("\n")).not.toContain(`${created} [`);
      },
      ROW_GUARD_MS
    );

    test(
      "a new question on an issue lists the earlier issue, and not the issue it is on",
      async () => {
        useRowGuard(ROW_GUARD_MS);
        model.answerAtOnce();
        const { key } = await createIssue(PROJECT, "Billing retries a card");
        await untilEmbedded("Billing retries a card");

        const lines = await whileTheModelIsSlow("ask", [
          "--issue",
          key,
          "--question",
          SAME_AS_A_QUESTION,
        ]);

        expect(lines[0]).toEndWith(`: ${SAME_AS_A_QUESTION}`);
        expect(lines[1]).toBe(MEANING_HEADER);
        expect(lines.join("\n")).toContain(`- ${earlier} [in_progress] ${EARLIER} → `);
        expect(lines.join("\n")).not.toContain(`- ${key} [`);
      },
      ROW_GUARD_MS
    );

    test(
      "a new question in a project document lists the earlier issue, and not the document it is in",
      async () => {
        useRowGuard(ROW_GUARD_MS);
        model.answerAtOnce();
        const { artifact } = await asPerson<{ artifact: { slug: string } }>(
          "POST",
          `/api/v1/projects/${PROJECT}/artifacts`,
          { name: "billing.md", content: "# Billing\n\nHow billing asks a bank again.\n" }
        );
        await untilEmbedded("How billing asks a bank again.");

        const lines = await whileTheModelIsSlow("doc-edit", [
          "--project",
          PROJECT,
          "--artifact",
          artifact.slug,
          "--ops-json",
          JSON.stringify([
            {
              op: "insert",
              after: "end",
              markdown: `:::ask{urgency="med"}\n${SAME_AS_A_QUESTION}\n:::\n`,
            },
          ]),
        ]);

        expect(lines[0]).toStartWith("Applied 1 ops");
        expect(lines[1]).toStartWith("Ask block ");
        expect(lines[2]).toBe(MEANING_HEADER);
        expect(lines.join("\n")).toContain(`- ${earlier} [in_progress] ${EARLIER} → `);
        expect(lines.join("\n")).not.toContain("- billing.md (");
      },
      ROW_GUARD_MS
    );
  }
);
