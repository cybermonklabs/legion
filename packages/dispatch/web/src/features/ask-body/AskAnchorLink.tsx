import type { Ask } from "@legion/contracts";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import {
  calloutSuccessBodyText,
  pageWordsText,
  quoteAccentBorder,
  quoteBodyText,
  successQuoteAccentBorder,
  textPrimaryOnSuccessCallout,
} from "../../theme/classes";
import { linkHoverText, linkText, pageInkText, pageLineBorder } from "../../theme/shell-classes";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import type { AskPalette, TextMarks } from "./ask-text";

const TONES = {
  main: {
    success: {
      link: textPrimaryOnSuccessCallout,
      quote: `${successQuoteAccentBorder} ${calloutSuccessBodyText}`,
    },
    surface: {
      link: `${linkText} ${linkHoverText}`,
      quote: `${quoteAccentBorder} ${quoteBodyText}`,
    },
  },
  page: {
    success: { link: pageInkText, quote: `${pageLineBorder} ${pageWordsText}` },
    surface: { link: pageInkText, quote: `${pageLineBorder} ${pageWordsText}` },
  },
} as const;

export function AskAnchorLink({ ask }: { ask: Ask }): ReactNode {
  const { anchor, anchor_artifact: artifact } = ask;
  if (anchor === null || artifact === undefined) {
    return null;
  }
  const fragment =
    anchor.block_id === undefined || anchor.block_id === null ? "" : blockFragment(anchor.block_id);
  if (ask.issue_key !== null) {
    const route = artifact.primary
      ? buildIssuePath({ key: ask.issue_key, kind: "spec" })
      : buildIssuePath({ key: ask.issue_key, kind: "artifact", slug: artifact.slug });
    return (
      <Link className="underline" to={`${route}${fragment}`}>
        {artifact.name}
      </Link>
    );
  }
  return (
    <Link
      className="underline"
      to={`${buildProjectPath({ kind: "document", project: artifact.project, slug: artifact.slug })}${fragment}`}
    >
      {artifact.name}
    </Link>
  );
}

export function AskAnchorHeader({
  ask,
  inBlock,
  marks,
  palette = "main",
  quoteSpacing = "compact",
  tone,
}: {
  ask: Ask;
  inBlock: boolean;
  marks?: TextMarks;
  palette?: AskPalette;
  quoteSpacing?: "compact" | "roomy";
  tone: "success" | "surface";
}): ReactNode {
  const { anchor, anchor_artifact: artifact } = ask;
  if (inBlock || anchor === null) {
    return null;
  }
  const tones = TONES[palette][tone];
  return (
    <div data-ask-anchor="">
      {artifact === undefined ? null : (
        <p
          className={
            tone === "success"
              ? `mb-2 font-medium ${tones.link}`
              : `mb-2 text-sm font-medium ${tones.link}`
          }
          {...marks?.authorText}
        >
          <AskAnchorLink ask={ask} />
        </p>
      )}
      <blockquote
        className={`${quoteSpacing === "roomy" ? "mb-3" : "mb-2"} border-l-2 pl-3 ${tones.quote}`}
        {...marks?.authorText}
      >
        {}
        {anchor.quote}
      </blockquote>
    </div>
  );
}
