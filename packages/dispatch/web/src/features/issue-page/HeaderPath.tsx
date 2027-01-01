import { CONTROL_TARGET, PaletteScope, TextButton } from "@legion/design/ui";
import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import { linkHoverText, pageInkText, pageQuietText } from "../../theme/shell-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { foldAncestors, foldedAncestorsLabel, type HeaderAncestor } from "./header-ancestors";
import { chipWords } from "./node-row-chip";
import { authorText, pageChrome } from "./page-structure";

export const PARENT_TITLE_LIMIT = 40;

export const PATH_TITLE_ATTRIBUTE = "data-path-title";

function Chevron(): ReactNode {
  return (
    <span
      aria-hidden="true"
      className="shrink-0 max-[761px]:min-w-0 max-[761px]:shrink max-[761px]:overflow-hidden"
      {...pageChrome}
    >
      ›
    </span>
  );
}

function AncestorLink({
  ancestor,
  parent,
}: {
  readonly ancestor: HeaderAncestor;
  readonly parent: boolean;
}): ReactNode {
  const title = parent ? ancestor.title : undefined;
  return (
    <Link
      className={`${CONTROL_TARGET} inline-flex min-w-0 items-baseline gap-1 max-[761px]:shrink-[99] ${linkHoverText}`}
      to={buildIssuePath({ key: ancestor.key, kind: "issue" })}
      {...authorText}
    >
      <span className="shrink-0 underline underline-offset-2 max-[761px]:min-w-0 max-[761px]:shrink max-[761px]:truncate">
        {ancestor.key}
      </span>
      {title === undefined ? null : (
        <>
          <span
            aria-hidden="true"
            className={`min-w-0 truncate max-[761px]:hidden ${pageInkText}`}
            {...{ [PATH_TITLE_ATTRIBUTE]: "" }}
          >
            {chipWords(title, PARENT_TITLE_LIMIT)}
          </span>
          <span className="sr-only">{title}</span>
        </>
      )}
    </Link>
  );
}

export function HeaderPath({
  ancestors,
  issueKey,
  project,
}: {
  readonly ancestors: readonly HeaderAncestor[];
  readonly issueKey: string;
  readonly project: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const { drawn, folded } = foldAncestors(ancestors, open);
  return (
    <div
      className={`flex min-w-0 flex-nowrap items-center gap-x-1 text-xs font-medium ${pageQuietText}`}
      data-testid="issue-path"
    >
      <span className="shrink-0 max-[761px]:hidden" {...authorText}>
        {project}
      </span>
      <span className="contents max-[761px]:hidden">
        <Chevron />
      </span>
      {drawn.map((ancestor, index) => (
        <span
          className={`flex items-center gap-x-1 ${index === drawn.length - 1 ? "min-w-0" : "shrink-0 max-[761px]:min-w-0 max-[761px]:shrink"}`}
          key={ancestor.key}
        >
          <AncestorLink ancestor={ancestor} parent={index === drawn.length - 1} />
          <Chevron />
          {index !== 0 || folded === 0 ? null : (
            <>
              <PaletteScope name="page">
                <TextButton onClick={() => setOpen(true)} tone="muted" {...pageChrome}>
                  {foldedAncestorsLabel(folded)}
                </TextButton>
              </PaletteScope>
              <Chevron />
            </>
          )}
        </span>
      ))}
      <span className={`shrink-0 font-semibold ${pageInkText}`} {...authorText}>
        {issueKey}
      </span>
      <CopyRefButton
        className={`${CONTROL_TARGET} size-6 min-h-6! min-w-6!`}
        primary={{ label: `issue key ${issueKey}`, value: issueKey }}
        route={{ key: issueKey, kind: "issue" }}
      />
    </div>
  );
}
