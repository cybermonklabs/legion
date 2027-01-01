import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useRef } from "react";

import { artifactBlocksQuery, heldIssueQuery, issueTimelineQuery } from "../../api/queries";
import type { Artifact, IssueDetails } from "../../api/types";
import { moveTheBox, scrollportTop, whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { isOwnDocument } from "./own-documents";

// No child, no route whose steps would stand in the chart, no pull request, and no document beside
// the issue's own. The read's task progress counts the boxes of the spec, not the plan's tasks.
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

// While the chart is read, its place stays open over the rest of the first screen, so that the
// text starts below it and the chart's arrival moves the text out of sight. It opens once the page
// knows of work to chart. The plan's blocks mostly come before its text, so a small issue opens
// no place.
export function useChartPlaceHeld(issueKey: string, plan: Artifact | undefined): boolean {
  const client = useQueryClient();
  const timeline = useQuery(issueTimelineQuery(issueKey));
  const blocks = useQuery({ ...artifactBlocksQuery(plan?.id ?? ""), enabled: plan !== undefined });
  // A failed read is pending again while it is read anew; the place stays closed then.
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

// The chart above the plan's text arrives, and can change its height, after the text. A browser
// that anchors the scroll keeps a reader who stands in the text where they are, but not at the top
// of the page, where a link into the text can leave its target in the first screen; and not every
// browser anchors. So the text stays where it stood once the reader has scrolled, and while a link
// into it holds the place the page took the reader to.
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
