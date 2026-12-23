def corrected_type: "aws:servicediscovery/ServiceHealthCheckCustomConfig:ServiceHealthCheckCustomConfig";
def corrected_output: "failureThreshold";

def description_paths: [paths(strings) | select(.[-1] == "description")];
def descriptions: . as $doc | reduce description_paths[] as $p ({}; .[$p | tojson] = ($doc | getpath($p)));
def stripped: delpaths(description_paths);

def required_outputs: .language.nodejs.requiredOutputs // [];

def diffs($a; $b; $p):
  if $a == $b then empty
  elif ($a | type) != ($b | type) then $p
  elif ($a | type) == "object" then
    ($a + $b | keys[]) as $k
    | if ($a | has($k)) and ($b | has($k)) then diffs($a[$k]; $b[$k]; $p + [$k]) else $p + [$k] end
  elif ($a | type) == "array" and ($a | length) == ($b | length) then
    range(0; $a | length) as $i | diffs($a[$i]; $b[$i]; $p + [$i])
  else $p
  end;

def correction_problems($stock; $fresh):
  ($stock.types[corrected_type]) as $st
  | ($fresh.types[corrected_type]) as $ft
  | if ($st | type) != "object" or ($ft | type) != "object" then
      ["the stock or the fresh schema has no type \(corrected_type)"]
    elif any($st | required_outputs | .[]; . == corrected_output) then
      ["the stock \(corrected_type) already requires the output \(corrected_output)"]
    elif ($ft | required_outputs | sort) != ($st | required_outputs + [corrected_output] | sort) then
      ["the fresh \(corrected_type) requires the outputs \($ft | required_outputs | tojson), not the stock \($st | required_outputs | tojson) and \(corrected_output)"]
    else []
    end;

def undo_correction($stock):
  ($stock.types[corrected_type]) as $st
  | ($st | required_outputs) as $outputs
  | if ($outputs | length) > 0 then
      .types[corrected_type].language.nodejs.requiredOutputs = $outputs
    else
      del(.types[corrected_type].language.nodejs.requiredOutputs)
      | if .types[corrected_type].language.nodejs == {} and $st.language.nodejs == null then
          del(.types[corrected_type].language.nodejs)
        else . end
      | if .types[corrected_type].language == {} and $st.language == null then
          del(.types[corrected_type].language)
        else . end
    end;

def compare:
  $old[0] as $stock_doc
  | $new[0] as $fresh_doc
  | $ARGS.named.stock_version as $stock_version
  | $ARGS.named.version as $version
  | ($stock_doc | descriptions) as $stock_descriptions
  | ($fresh_doc | descriptions) as $fresh_descriptions
  | ($stock_doc | stripped) as $stock
  | ($fresh_doc | stripped) as $fresh_stripped
  | [
      if $stock.version != $stock_version then
        "the stock schema's version is \($stock.version | tojson), not \($stock_version)"
      else empty end,
      if $fresh_stripped.version != $version then
        "the fresh schema's version is \($fresh_stripped.version | tojson), not \($version)"
      else empty end
    ] as $version_problems
  | (if $version_problems == [] then $fresh_stripped | .version = $stock.version else $fresh_stripped end) as $fresh_versioned
  | correction_problems($stock; $fresh_versioned) as $correction_problems
  | (if $correction_problems == [] then $fresh_versioned | undo_correction($stock) else $fresh_versioned end) as $fresh
  | {
      stockVersion: $stock_version,
      version: $version,
      allowed: ["version", "types/\(corrected_type)/language/nodejs/requiredOutputs: \(corrected_output)"],
      problems: ($version_problems + $correction_problems),
      structuralDifferences: [limit($ARGS.named.shown; diffs($stock; $fresh; []))],
      descriptionDifferences: (
        ($stock_descriptions | keys) + ($fresh_descriptions | keys)
        | unique
        | map(select($stock_descriptions[.] != $fresh_descriptions[.]) | fromjson)
      )
    };

def same: [limit($ARGS.named.shown; diffs($old[0]; $new[0]; []))];

if $ARGS.named.command == "compare" then compare
elif $ARGS.named.command == "same" then same
else error("schema.jq: --arg command is compare or same, not \($ARGS.named.command | tojson)")
end
