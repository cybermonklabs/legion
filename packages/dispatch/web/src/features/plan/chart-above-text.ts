import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useRef } from "react";

import { artifactBlocksQuery, heldIssueQuery, issueTimelineQuery } from "../../api/queries";
import type { Artifact, IssueDetails } from "../../api/types";
import { moveTheBox, scrollportTop, whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { isOwnDocument } from "./own-documents";

function noWorkBesideThePlan(issue: IssueDetails): boolean {
  return (
    issue.progress.children === null &&
    issue.route === null &&
    issue.pull_request === undefined &&
    (issue.artifacts ?? []).every(
      (document) => document.kind !== "doc" || isOwnDocument(issue, document)
    )
  );
}

export function useChartPlaceHeld(issueKey: string, plan: Artifact | undefined): boolean {
  const client = useQueryClient();
  const timeline = useQuery(issueTimelineQuery(issueKey));
  const blocks = useQuery({ ...artifactBlocksQuery(plan?.id ?? ""), enabled: plan !== undefined });
  const answered = timeline.data !== undefined || timeline.isError || timeline.errorUpdateCount > 0;
  if (answered) return false;
  const issue = client.getQueryData<IssueDetails>(heldIssueQuery(client, issueKey).queryKey);
  if (issue === undefined || !noWorkBesideThePlan(issue)) return true;
  return blocks.data?.some((block) => block.type === "plan_task") === true;
}

function whereTheTextStands(chart: HTMLElement): number | undefined {
  const text = chart.nextElementSibling;
  if (text === null || text.getClientRects().length === 0) return undefined;
  return text.getBoundingClientRect().top - scrollportTop(whatScrolls(chart));
}

export function useTextStaysUnder(
  box: HTMLElement | null,
  address: string | undefined,
  textDrawn: boolean
): void {
  const link = useRef({ holds: false });
  useLayoutEffect(() => {
    const place = { holds: address !== undefined };
    link.current = place;
    if (!place.holds) return;
    return watchTheReadersScroll(() => {
      place.holds = false;
    });
  }, [address]);
  const drawn = useRef(textDrawn);
  useLayoutEffect(() => {
    drawn.current = textDrawn;
  }, [textDrawn]);
  useLayoutEffect(() => {
    if (box === null) return;
    let stood = whereTheTextStands(box);
    let away = whereTheReaderIs(whatScrolls(box));
    const read = () => {
      stood = whereTheTextStands(box);
      away = whereTheReaderIs(whatScrolls(box));
    };
    const sizes = new ResizeObserver(() => {
      const now = whereTheTextStands(box);
      const kept =
        away > 0 || (stood !== undefined && stood < 0) || (link.current.holds && drawn.current);
      if (
        stood !== undefined &&
        now !== undefined &&
        now !== stood &&
        kept &&
        !theReaderIsScrolling()
      ) {
        moveTheBox(whatScrolls(box), now - stood);
      }
      read();
    });
    sizes.observe(box);
    window.addEventListener("scroll", read, { capture: true, passive: true });
    return () => {
      sizes.disconnect();
      window.removeEventListener("scroll", read, true);
    };
  }, [box]);
}
