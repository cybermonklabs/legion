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
  if (!navigator.serviceWorker || login === undefined) return null;
  return (
    <Suspense fallback={null}>
      <PushBrowser login={login} />
    </Suspense>
  );
}

export const contribution = {
  id: "push-browser",
  order: 20,
  place: "signed-in",
  Mount: PushOfThisBrowser,
} satisfies ShellMountContribution;
