import { useEffect, useState } from "react";

import { readDeployment } from "../shell/DeploymentResilience";

const ASK_AGAIN_MS = 60_000;

/** Whether the build that this page runs is behind the one that is served, asked while `asking` and
 *  again each minute: during a roll two builds are served, and only its end tells. */
export function useBuildBehind(asking: boolean): boolean {
  const [behind, setBehind] = useState(false);
  useEffect(() => {
    if (!asking || behind) return;
    let listening = true;
    const ask = () => {
      readDeployment().then(
        (deployment) => {
          if (listening && deployment === "changed") setBehind(true);
        },
        () => undefined
      );
    };
    ask();
    const again = window.setInterval(ask, ASK_AGAIN_MS);
    return () => {
      listening = false;
      window.clearInterval(again);
    };
  }, [asking, behind]);
  return behind;
}
