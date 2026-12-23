import { HEADER_DPOP_HOLDER } from "../wire";

export interface StubTrade {
  readonly form: URLSearchParams;
  readonly proofHeader: Record<string, unknown>;
  readonly proofClaims: Record<string, unknown>;
  readonly holderHeader: Record<string, unknown>;
  readonly holderClaims: Record<string, unknown>;
}

export interface StubAnswer {
  readonly status?: number;
  readonly body: Record<string, unknown>;
  readonly nonce?: string;
  readonly headers?: Readonly<Record<string, string>>;
}

export function stubBroker(
  answer: (trade: StubTrade, count: number) => StubAnswer | Promise<StubAnswer>
): {
  readonly url: string;
  readonly trades: StubTrade[];
  stop(): void;
} {
  const trades: StubTrade[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const read = (proof: string, at: number): Record<string, unknown> => {
        const parts = proof.split(".");
        return parts.length < 3
          ? {}
          : (JSON.parse(Buffer.from(parts[at] as string, "base64url").toString("utf8")) as Record<
              string,
              unknown
            >);
      };
      const proof = request.headers.get("DPoP") ?? "";
      const holder = request.headers.get(HEADER_DPOP_HOLDER) ?? "";
      const trade: StubTrade = {
        form: new URLSearchParams(await request.text()),
        proofHeader: read(proof, 0),
        proofClaims: read(proof, 1),
        holderHeader: read(holder, 0),
        holderClaims: read(holder, 1),
      };
      trades.push(trade);
      const given = await answer(trade, trades.length);
      return Response.json(given.body, {
        status: given.status ?? 200,
        headers: {
          ...given.headers,
          ...(given.nonce === undefined ? {} : { "DPoP-Nonce": given.nonce }),
        },
      });
    },
  });
  return { url: `http://127.0.0.1:${server.port}`, trades, stop: () => server.stop(true) };
}

export function accepted(accessToken: string, seconds: number): Record<string, unknown> {
  return {
    access_token: accessToken,
    issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
    token_type: "DPoP",
    expires_in: seconds,
    credential_id: "cred-1",
  };
}

const UNREADABLE_KEY_SET_ANSWERS = new URL(
  "../../../envoy/internal/cipher/api/testdata/unreadable-key-set-answers.json",
  import.meta.url
);

interface CapturedAnswer {
  readonly status: number;
  readonly retry_after: string;
  readonly content_type: string;
  readonly body: Record<string, unknown>;
}

export async function keySetOutage(): Promise<StubAnswer> {
  const answers = (await Bun.file(UNREADABLE_KEY_SET_ANSWERS).json()) as {
    readonly token_endpoint: CapturedAnswer;
  };
  const captured = answers.token_endpoint;
  if (captured.status !== 503 || captured.retry_after !== "5") {
    throw new Error(
      `the broker's token endpoint answer through an unreadable key set is ${captured.status} with Retry-After ${JSON.stringify(captured.retry_after)}; these rows read it as 503 asking for 5 s`
    );
  }
  return {
    status: captured.status,
    body: captured.body,
    headers: { "Content-Type": captured.content_type, "Retry-After": captured.retry_after },
  };
}

export function asking(answer: StubAnswer, seconds: string): StubAnswer {
  return { ...answer, headers: { ...answer.headers, "Retry-After": seconds } };
}

export async function refusalOf(run: () => Promise<unknown>): Promise<Error | null> {
  return await run().then(
    () => null,
    (error: unknown) => error as Error
  );
}
