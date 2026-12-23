import { ComposerPrimitive } from "@assistant-ui/react";
import { PopoverTrigger } from "@legion/design/ui";
import type { ComponentProps } from "react";

function Other({ render }: { render: ComponentProps<"span">["children"] }) {
  return render;
}

export function ReviewFaults({ active }: { active: boolean }) {
  return (
    <section>
      <PopoverTrigger
        render={
          <span>
            <Other render={<button type="button" />} />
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
        render={<button type="button" />}
        data-fixture={<Other render={<button type="button" />} />}
        aria-label="Another render prop is not delegated"
      />
      <div style={{ padding: "13px 17px" }} />
      <div style={{ margin: "auto -13px 0" }} />
      <div style={{ gap: "4px 17px" }} />
      <div style={{ fontWeight: 650 }} />
      <div style={{ fontWeight: "650.5" }} />
      <div className="text-sm p-5" />
      <div className="hover:rounded-[13px]" />
      <div className="flex z-902" />
      <div className="hover:font-bold" />
      <div className="flex bg-red-500" />
      <div className={`text-sm ${active ? "flex" : "block"} gap-5 items-center`} />
    </section>
  );
}
