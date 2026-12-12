import { lazy, type ReactNode } from "react";

import { loadRowTextEntry } from "../../lib/row-text-entry";
import { IssuePage as TodaysIssuePage } from "../issue/IssuePage";
import { useIssuePageChoice } from "./choice";
import { FollowingReaderActsProvider } from "./reader-acts";

const IssueOutlinePage = lazy(() =>
  Promise.all([import("./IssueOutlinePage"), loadRowTextEntry()]).then(([module]) => ({
    default: module.IssueOutlinePage,
  }))
);

/**
 * The page an issue's address draws: the new page for a reader who chose it, else today's.
 *
 * The reader-act watch of the address's following stands above the choice: a stored choice that
 * draws the other page keeps that watch and ends it (`FollowingReaderActsProvider`), so the page
 * drawn in its place takes no initial landing.
 *
 * `app.tsx` loads this file with `lazy`, and the build names a lazy chunk after the module that
 * `import()` names, so this file is `IssuePage.tsx` and exports `IssuePage`: the chunk keeps the
 * name `IssuePage-<hash>.js`, and the browser rows that abort or hold `/assets/IssuePage-*.js`
 * keep their meaning. Today's page is imported statically, so that chunk holds it as it does
 * now; the new page is loaded with `lazy`, so a reader with the setting off downloads nothing of
 * it, and the app's `Suspense` shows today's skeleton while its chunk loads.
 */
export function IssuePage(): ReactNode {
  const [choice] = useIssuePageChoice();
  return (
    <FollowingReaderActsProvider choice={choice}>
      {choice === "outline" ? <IssueOutlinePage /> : <TodaysIssuePage />}
    </FollowingReaderActsProvider>
  );
}
