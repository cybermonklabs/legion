import { randomUUID } from "node:crypto";
import { formatSendOrder, SEND_ORDER_HEADER, SEND_ORDER_LAUNCH_ENV } from "./standin-send-order";

const named = process.env[SEND_ORDER_LAUNCH_ENV];
if (named === undefined || !/^\d+$/.test(named) || !Number.isSafeInteger(Number(named))) {
  throw new Error(`${SEND_ORDER_LAUNCH_ENV} names no launch of this pane's Oh My Pi: ${named}`);
}
const launch = Number(named);
const thread = randomUUID();

const unnumbered = globalThis.fetch;
let calls = 0;

async function numbered(input: string | URL | Request, init?: RequestInit): Promise<Response> {
  calls += 1;
  const order = formatSendOrder({ launch, thread, call: calls });
  const headers = new Headers(
    init?.headers ?? (input instanceof Request ? input.headers : undefined)
  );
  headers.set(SEND_ORDER_HEADER, order);
  return unnumbered(input, { ...init, headers });
}

globalThis.fetch = Object.assign(numbered, unnumbered);

/**
 * Oh My Pi loads a file only as an extension with a default export.
 * The numbering starts when the module loads, before this is called: an extension that loads later may take `fetch` into a client of its own while it loads.
 */
export default function standinSendOrder(): void {}
