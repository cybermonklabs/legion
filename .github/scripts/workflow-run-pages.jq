# Input is every page of one filtered workflow-run query, slurped by jq -s.
# Validate the whole list before a caller filters out runs it cannot reuse.
def require(ok; msg): if ok then . else error(msg) end;

def complete_workflow_runs:
  require(length > 0; "no page of GitHub's list of workflow runs")
  | require(all(.[]; .total_count | type == "number" and . >= 0 and floor == .);
      "workflow-run pages need a nonnegative integer total_count on every page")
  | .[0].total_count as $total
  | require(all(.[]; .total_count == $total); "workflow-run pages disagree on total_count")
  | require($total < 1000;
      "total_count \($total) reaches GitHub's filtered workflow-run limit of 1000; some runs may be missing")
  | [.[].workflow_runs[].id] as $ids
  | ($ids | unique | length) as $listed
  | require(($ids | length) == $listed; "duplicate workflow-run IDs in list with total_count \($total)")
  | require($listed == $total;
      "incomplete workflow-run list: \($listed) distinct runs, but total_count is \($total)")
  | .[].workflow_runs[];
