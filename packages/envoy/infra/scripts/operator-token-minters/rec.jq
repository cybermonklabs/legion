def rec: map(tostring) | if add // "" | test("[[:cntrl:]]") then map(gsub("[[:cntrl:]]"; " ")) else . end | join("\u001f");
def is_one_array($slurped): ($slurped | length) == 1 and ($slurped[0] | type) == "array";
def one_array($slurped; $what):
  if is_one_array($slurped) then $slurped[0]
  else error("\($what) is not one JSON array: the file holds \($slurped | length) value(s)") end;
def once_by_key:
  . as $in
  | try (reduce .[] as $r ({s: {}, o: []};
      ($r.key) as $k
      | if .s[$k] then . else .s[$k] = true | .o[.o | length] = $r end) | .o)
    catch ($in | reduce .[] as $r ([]; if any(.[]; .key == $r.key) then . else . + [$r] end));
def objs: if type == "array" then .[] | objs
          elif type == "object" and (.kind // "") == "List" then (.items // [])[] | objs
          elif type == "object" then . else empty end;
