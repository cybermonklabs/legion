import type { ReactNode } from "react";

import { type ShellMountContribution, useSignInLinkWordsId } from "../../contributions/mount";
import { KeptWrites } from "./KeptWrites";

function KeptWritesOnSignIn(): ReactNode {
  return <KeptWrites notKeptWordsId={useSignInLinkWordsId()} />;
}

export const contribution = {
  id: "kept-writes",
  order: 10,
  place: "signed-out",
  Mount: KeptWritesOnSignIn,
} satisfies ShellMountContribution;
