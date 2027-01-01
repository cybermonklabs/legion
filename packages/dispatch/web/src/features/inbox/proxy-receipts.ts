import { useQuery } from "@tanstack/react-query";
import { useRef, useState } from "react";
import type { DispatchFeedbackSources } from "../../../../../../skills/owner-proxy/scripts/lib/dispatch-feedback-act";
import { readMarkedEntries } from "../../../../../../skills/owner-proxy/scripts/lib/entry-format";
import { api } from "../../api/client";
import { isProxyLedgerName, myProxyReceiptsKey } from "../../api/queries";

type ProxySender = NonNullable<DispatchFeedbackSources["proxySenders"]>[number];
interface ReceiptRead {
  senders: ProxySender[];
  missing: string[];
}

const LEDGER_REF =
  /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)(?:\/(?:artifact\/([A-Za-z0-9_.-]+)|(spec)))?$/;

function receiptEntry(raw: unknown): ProxySender | undefined {
  if (raw === null || typeof raw !== "object" || !("type" in raw) || raw.type !== "confirmed") {
    return undefined;
  }
  if (!("source_id_kind" in raw) || raw.source_id_kind !== "event") return undefined;
  if (
    !("source_event_id" in raw) ||
    typeof raw.source_event_id !== "number" ||
    !Number.isSafeInteger(raw.source_event_id) ||
    raw.source_event_id < 1 ||
    !("source_id" in raw) ||
    raw.source_id !== String(raw.source_event_id) ||
    !("judge_session" in raw) ||
    typeof raw.judge_session !== "string" ||
    !raw.judge_session.trim() ||
    !("token_id" in raw) ||
    typeof raw.token_id !== "string" ||
    !raw.token_id.trim()
  ) {
    throw new Error("The confirmed event has no exact judge session, token ID and event ID");
  }
  return { eventId: raw.source_event_id, session: raw.judge_session, tokenId: raw.token_id };
}

function readReceipts(markdown: string, name: string): ReceiptRead {
  const read: ReceiptRead = { senders: [], missing: [] };
  for (const section of ["questions", "approvals"]) {
    const { entries, bad } = readMarkedEntries(markdown, section, receiptEntry);
    for (const entry of entries) if (entry !== undefined) read.senders.push(entry);
    for (const entry of bad) read.missing.push(`${name}, line ${entry.line}`);
  }
  return read;
}

async function readDispatchReceipts(ref: string): Promise<ReceiptRead> {
  const key = LEDGER_REF.exec(ref);
  const project = key?.[1];
  if (project === undefined) throw new Error("The Dispatch ledger address is invalid");
  const slug = key?.[2] ?? key?.[3];
  if (slug !== undefined) {
    const owner = project.includes("-") ? { issue: project } : { project };
    return readReceipts((await api.ownerArtifactText(owner, slug)).markdown, ref);
  }
  const documents: { id: string; name: string }[] = [];
  const result: ReceiptRead = { senders: [], missing: [] };
  let offset = 0;
  let total: number | undefined;
  const seen = new Set<string>();
  for (;;) {
    try {
      const page = await api.listProjectArtifacts(project, { issue: "none", limit: 200, offset });
      if (
        page.items === null ||
        page.offset !== offset ||
        (total !== undefined && page.total !== total) ||
        (page.items.length === 0 && offset < page.total) ||
        page.items.some(({ id }) => seen.has(id))
      ) {
        throw new Error("The ledger document list changed while it was read");
      }
      total = page.total;
      for (const { id, kind, name } of page.items) {
        seen.add(id);
        if (kind === "doc" && isProxyLedgerName(name)) documents.push({ id, name });
      }
      offset += page.items.length;
      if (offset >= page.total) break;
    } catch {
      result.missing.push(`${ref}, document list at offset ${offset}`);
      break;
    }
  }
  for (let start = 0; start < documents.length; start += 4) {
    const batch = await Promise.all(
      documents.slice(start, start + 4).map(async ({ id, name }) => {
        try {
          return readReceipts((await api.getArtifactText(id)).markdown, name);
        } catch {
          return { senders: [], missing: [name] };
        }
      })
    );
    for (const read of batch) {
      result.senders.push(...read.senders);
      result.missing.push(...read.missing);
    }
  }
  return result;
}

export function useProxyReceipts(
  owner: string | undefined,
  ref: string | undefined,
  needed: boolean
) {
  const [file, setFile] = useState<{ owner: string; read: ReceiptRead }>();
  const request = useRef(0);
  const local = owner !== undefined && file?.owner === owner ? file.read : undefined;
  const source = useQuery({
    enabled: needed && owner !== undefined && ref !== undefined,
    queryKey: [...myProxyReceiptsKey, owner, ref],
    queryFn: () => readDispatchReceipts(ref ?? ""),
  });
  async function loadFile(picked: File) {
    if (owner === undefined) return;
    const ticket = ++request.current;
    let read: ReceiptRead;
    try {
      read = readReceipts(await picked.text(), picked.name);
      if (read.senders.length === 0 && read.missing.length === 0) {
        read.missing.push(`${picked.name} contains no confirmed Dispatch receipts`);
      }
    } catch {
      read = { senders: [], missing: [picked.name] };
    }
    if (ticket === request.current) setFile({ owner, read });
  }
  const read = ref === undefined ? local : source.data;
  const sources: DispatchFeedbackSources | undefined =
    owner === undefined || read === undefined ? undefined : { owner, proxySenders: read.senders };
  const missing = source.error?.message ?? read?.missing.join(", ");
  return {
    available: ref !== undefined || local !== undefined,
    loading: needed && ref !== undefined && source.isPending,
    loadFile: ref === undefined && owner !== undefined ? loadFile : undefined,
    missing,
    retry: ref === undefined ? undefined : () => void source.refetch(),
    retrying: source.isFetching,
    sources,
  };
}
