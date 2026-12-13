import "../web/src/zod-jitless";

import { QueryClientProvider, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";
import { useEventFeed } from "../web/src/api/event-feed";
import { prioritiesQuery, whoAmIQuery } from "../web/src/api/queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../web/src/api/query-client";
import { PriorityDescription } from "../web/src/features/priorities/PriorityDescription";
import { usePriorityWrites } from "../web/src/features/priorities/priority-writes";
import { writesOf } from "../web/src/features/writes/write-store";
import "../web/src/styles.css";

const client = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
const parameters = new URLSearchParams(window.location.search);
const priorityId = parameters.get("priority");
if (!priorityId) throw new Error("the instrumented component host requires an actual priority id");

function PriorityHost({ id }: { id: string }) {
  useEventFeed();
  const listing = useQuery(prioritiesQuery());
  const shown = useMemo(() => [id], [id]);
  const { canWrite, describe, keep, kept, keptMadeOn } = usePriorityWrites(shown);
  const [permission, setPermission] = useState(parameters.get("writable") !== "false");
  const priority = listing.data?.priorities?.find((one) => one.id === id);
  if (listing.isError) throw listing.error;
  if (!priority) return <p role="status">Reading the actual priority.</p>;
  return (
    <main data-html-flow-instrumented="public-canWrite-only">
      <h1>Instrumented description component</h1>
      {/* Keep native composition active until the public permission input changes. */}
      <button
        onClick={() => setPermission((current) => !current)}
        onPointerDown={(event) => event.preventDefault()}
        type="button"
      >
        {permission ? "Set canWrite false" : "Set canWrite true"}
      </button>
      <output aria-label="Public canWrite">{String(canWrite && permission)}</output>
      <PriorityDescription
        canWrite={canWrite && permission}
        description={priority.description}
        descriptionTree={priority.description_tree}
        descriptionTreeExact={priority.description_tree_exact}
        kept={kept(id, "description", priority.description)}
        keptMadeOn={(text) => keptMadeOn(id, "description", text)}
        label="Description"
        onKeptChange={(texts) => keep(id, "description", texts)}
        onSave={(next, from, on) => describe(id, next, from, on, `Description of ${id}`)}
      />
    </main>
  );
}

function SignedInHost({ id }: { id: string }) {
  const who = useQuery(whoAmIQuery());
  const queryClient = useQueryClient();
  const [readyFor, setReadyFor] = useState<string>();
  useEffect(() => {
    if (!who.data) return;
    writesOf(queryClient).signedIn(who.data.login);
    setReadyFor(who.data.login);
  }, [queryClient, who.data]);
  if (who.isError) throw who.error;
  if (!who.data || readyFor !== who.data.login)
    return <p role="status">Reading the actual sign-in.</p>;
  if (who.data.kind !== "user")
    throw new Error("the component host requires an actual human session");
  return <PriorityHost id={id} />;
}

window.__dispatchEditorHandles = new WeakMap();
const root = document.getElementById("root");
if (!root) throw new Error("the instrumented host document has no root");
createRoot(root).render(
  <QueryClientProvider client={client}>
    <BrowserRouter>
      <SignedInHost id={priorityId} />
    </BrowserRouter>
  </QueryClientProvider>
);
