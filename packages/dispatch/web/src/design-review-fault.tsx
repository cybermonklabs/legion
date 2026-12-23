import { ComposerPrimitive } from "@assistant-ui/react";
import { PopoverTrigger } from "@legion/design/ui";
import type { ReactElement } from "react";

function Other({ render }: { render: ReactElement }) {
  return render;
}

export function ReviewFaults() {
  return (
    <section>
      <PopoverTrigger
        render={
          <span>
            <Other render={<button />} />
          </span>
        }
      />
      <ComposerPrimitive.Input
        render={
          <span>
            <Other render={<textarea />} />
          </span>
        }
      />
      <PopoverTrigger
        render={<button />}
        data-fixture={<Other render={<button />} />}
      />
      <div style={{ padding: "13px 17px" }} />
      <div style={{ margin: "auto -13px 0" }} />
      <div style={{ gap: "4px 17px" }} />
      <div style={{ fontWeight: 650 }} />
      <div style={{ fontWeight: "650.5" }} />
    </section>
  );
}
