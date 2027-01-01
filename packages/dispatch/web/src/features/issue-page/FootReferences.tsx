import { PaletteScope, TextButton } from "@legion/design/ui";
import { type ReactNode, useId, useRef, useState } from "react";

import { IssueReferencedBy } from "../refs/IssueReferencedBy";
import { useReferencedByMargin } from "../refs/referenced-by-pages";
import { buildDispatchReference } from "../refs/routes";
import { useRetryHandOff } from "./details-error";
import { useListPages } from "./details-leaves";
import { referencedByControlName } from "./details-names";
import { pageChrome } from "./page-structure";
import { firstUsable } from "./usable-control";

export function FootReferences({ issueKey }: { issueKey: string }): ReactNode {
  const reference = buildDispatchReference({ key: issueKey, kind: "issue" });
  const listed = useReferencedByMargin(reference, "details");
  const [open, setOpen] = useState(false);
  const panel = useId();
  const pages = useListPages();
  const value = useRef<HTMLDivElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const retry = useRetryHandOff(() =>
    firstUsable(value.current?.querySelector<HTMLElement>("a[href]"), control.current)
  );
  return (
    <section
      aria-label={referencedByControlName(undefined)}
      className="flex min-w-0 flex-col items-start gap-2"
      data-testid="issue-foot-references"
      ref={value}
    >
      <PaletteScope name="page">
        <TextButton
          aria-controls={open ? panel : undefined}
          aria-expanded={open}
          onClick={() => setOpen((shown) => !shown)}
          ref={control}
          {...pageChrome}
        >
          {referencedByControlName(listed)}
        </TextButton>
      </PaletteScope>
      {open ? (
        <IssueReferencedBy
          className="w-full"
          page
          pages={pages}
          reference={reference}
          {...retry}
          toggle={{ id: panel }}
        />
      ) : null}
    </section>
  );
}
