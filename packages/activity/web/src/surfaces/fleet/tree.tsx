import { Button } from "@legion/design/ui";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useState } from "react";
import {
  type FleetRow,
  type FleetTreeRow,
  treeSchema,
} from "../../../../server/surfaces/fleet/contract";
import type { Selection } from "../../../../shared/contract";
import { isStaleGeneration } from "../../api";
import { activityPageOptions } from "../../pages";
import { CoverageNotice, LoadError } from "../../receipt";
import { LaunchEvidence, WindowBounds } from "./evidence";

interface TreeContext {
  selection: Selection;
  generation: string;
  // The fleet page's surface checkpoint: a history part moves it, so cached tree pages read at an
  // earlier one are not reused.
  checkpoint: string | null;
  placement: FleetRow;
  reload: () => void;
}

const dollars = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });
const whole = new Intl.NumberFormat("en-US");

function TreeMember({
  node,
  tree,
  depth,
  root,
}: {
  node: FleetTreeRow;
  tree: TreeContext;
  depth: number;
  root?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const selected =
    node.id === tree.placement.id &&
    node.host === (tree.placement.importHost ?? tree.placement.host);
  return (
    <li>
      <div className="fleet-member" style={{ paddingInlineStart: `min(${depth * 16}px, 12%)` }}>
        <div className="fleet-member-heading">
          <strong>{selected ? tree.placement.title : node.title}</strong>
          {selected && (
            <span className="fleet-status" data-selected>
              Selected session
            </span>
          )}
          {!root && node.hasChildren && (
            <Button
              variant="secondary-compact"
              aria-expanded={open}
              aria-label={`${open ? "Collapse" : "Expand"} ${node.title}`}
              onClick={() => setOpen(!open)}
            >
              {open ? "Hide children" : "Show children"}
            </Button>
          )}
        </div>
        <div className="fleet-evidence">
          {node.host} · <abbr title={node.id}>…{node.id.slice(-6)}</abbr>
        </div>
        <LaunchEvidence
          parent={null}
          starter={node.starter}
          firstEvent={node.firstEvent}
          launchRead={node.launchRead}
        />
      </div>
      {open && <TreeLevel tree={tree} branch={node} depth={depth + 1} />}
    </li>
  );
}

function TreeLevel({
  tree,
  depth,
  branch,
}: {
  tree: TreeContext;
  depth: number;
  branch?: FleetTreeRow;
}) {
  const { selection, generation, checkpoint, placement, reload } = tree;
  const params: Record<string, string> = {
    host: placement.host,
    session: placement.id,
    generation,
    ...(checkpoint === null ? {} : { checkpoint }),
  };
  if (branch) {
    params.branchHost = branch.host;
    params.branchSession = branch.id;
  }
  const query = useInfiniteQuery({
    ...activityPageOptions(
      "/api/fleet/tree",
      treeSchema,
      selection,
      params,
      (page) => page.children
    ),
    staleTime: Infinity,
  });
  const first = query.data?.pages[0];
  const stale = isStaleGeneration(query.error);
  const branchTitle = branch?.title ?? first?.root.title;
  return (
    <>
      {query.isPending && (
        <p className="fleet-tree-message" role="status">
          {branch ? "Loading children…" : "Loading launch tree…"}
        </p>
      )}
      {query.error && (
        <LoadError
          error={query.error}
          action={stale ? "Reload fleet" : "Retry"}
          reload={() => {
            if (stale) reload();
            else void (query.isFetchNextPageError ? query.fetchNextPage() : query.refetch());
          }}
        />
      )}
      {first && (
        <>
          {!branch && (
            <>
              <header className="fleet-tree-summary">
                <div>
                  <h3>Recorded price estimate</h3>
                  <strong className="fleet-price" data-price={first.spend.usd ?? "none"}>
                    {first.spend.usd === null ? (
                      "No price recorded"
                    ) : (
                      <data value={first.spend.usd}>{dollars.format(first.spend.usd)}</data>
                    )}
                  </strong>
                  <p
                    data-priced-members={first.spend.pricedMembers}
                    data-members={first.spend.members}
                    data-responses={first.spend.responses}
                  >
                    {whole.format(first.spend.pricedMembers)} of {whole.format(first.spend.members)}{" "}
                    sessions priced · {whole.format(first.spend.responses)} priced responses from{" "}
                    <WindowBounds window={first.spend.window} />
                  </p>
                </div>
                <CoverageNotice receipt={first.receipt} />
              </header>
              <p className="fleet-evidence">
                The tree starts at the earliest recorded ancestor. The estimate adds recorded model
                prices. It is not an invoice.
              </p>
              <ul className="fleet-nodes" aria-label="Recorded ancestor">
                <TreeMember node={first.root} tree={tree} depth={0} root />
              </ul>
            </>
          )}
          <ul className="fleet-nodes" aria-label={`Children of ${branchTitle}`}>
            {query.data?.pages.flatMap(({ children }) =>
              children.rows.map((node) => (
                <TreeMember
                  key={JSON.stringify([node.host, node.id])}
                  node={node}
                  tree={tree}
                  depth={depth}
                />
              ))
            )}
          </ul>
          {first.children.rows.length === 0 && (
            <p className="fleet-tree-message">No children recorded.</p>
          )}
          {query.hasNextPage && !query.isFetchNextPageError && (
            <div className="fleet-tree-message">
              <Button
                variant="secondary-compact"
                aria-label={`Load more children of ${branchTitle}`}
                pending={query.isFetchingNextPage}
                onClick={() => void query.fetchNextPage()}
              >
                Load more children
              </Button>
            </div>
          )}
        </>
      )}
    </>
  );
}

export function LaunchTree({ tree }: { tree: TreeContext }) {
  return (
    <section className="fleet-tree" aria-label={`Launch tree for ${tree.placement.title}`}>
      <TreeLevel tree={tree} depth={1} />
    </section>
  );
}
