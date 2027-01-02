import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense } from "react";

import { whoAmIQuery } from "../../api/queries";
import type { ShellMountContribution } from "../../contributions/mount";

const PushBrowser = lazy(() =>
  import("./PushBrowser").then(
    ({ PushBrowser }) => ({ default: PushBrowser }),
    () => ({ default: () => null })
  )
);

function PushOfThisBrowser(): ReactNode {
  const login = useQuery({ ...whoAmIQuery(), enabled: false, select: ({ login }) => login }).data;
  return navigator.serviceWorker && login !== undefined ? (
    <Suspense fallback={null}>
      <PushBrowser login={login} />
    </Suspense>
  ) : null;
}

export const contribution = {
  id: "push-browser",
  Mount: PushOfThisBrowser,
  order: 20,
  place: "signed-in",
} satisfies ShellMountContribution;
