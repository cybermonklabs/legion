import { Checkbox } from "@legion/design/ui";
import type { ReactNode } from "react";

import { useAnswerCardPreview } from "../search/AnswerCardPreference";

export function AnswerCardPreference(): ReactNode {
  const [shown, choose] = useAnswerCardPreview();
  return (
    <div className="mt-2 flex touch-floor:mt-3">
      <Checkbox
        checked={shown}
        label="Answer card in the search bar"
        onCheckedChange={choose}
        weight="medium"
      />
    </div>
  );
}
