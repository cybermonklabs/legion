export type ReviewMode = "ask" | "auto_review";

export function ReviewChoice({ value, choose }: { value: ReviewMode; choose: (mode: ReviewMode) => void }) {
  return (
    <label className="inline-flex items-center gap-2 text-xs">
      Approval for this run
      <select onChange={(event) => choose(event.target.value === "auto_review" ? "auto_review" : "ask")} value={value}>
        <option value="ask">Ask</option>
        <option value="auto_review">Auto-review</option>
      </select>
    </label>
  );
}
