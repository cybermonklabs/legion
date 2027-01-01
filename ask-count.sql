-- Read-only: it counts the texts that the new ask rule of search changes, and times both rules.
-- It makes functions in this session's temporary schema and writes no table. It prints counts, lengths, times,
-- field names and SQLSTATE codes only: no id, title, name or text, also when a step fails.
\set ON_ERROR_STOP on
\set VERBOSITY terse
\set SHOW_CONTEXT never
\set ECHO none
\pset pager off
\pset format unaligned
\timing on
set client_min_messages = error;
create or replace function pg_temp.ask_scan(markdown text, at_cut boolean) returns text
language plpgsql immutable parallel safe strict as $fn$
declare
  blanks constant text := E' \t';
  opener constant text := $re$^[A-Za-z0-9_-]+(?:\{[ \t\v\f]*(?:ITEM(?:[ \t\v\f]+ITEM)*[ \t\v\f]*)?\})?$$re$;
  attribute constant text := $re$(?:#[^\t "#&'.<=>`}]+|\.[A-Za-z0-9_-]+|id="[^"]+"|(?!(?:id|blockId)(?![A-Za-z0-9_-]))[A-Za-z0-9_-]+(?:="[^"]*"|(?= |\}$)))$re$;
  opens constant text := replace(opener, 'ITEM', attribute);
  -- What can stand on a line before an opening: markers, blanks and footnote labels.
  markers constant text := $re$(?:^|[\r\n])\uFEFF?(?:[ \t>*+.)0-9-]|\[\^[^\r\n]*\]:)*$re$;
  ask_line constant text := markers || $re$:{3,}ask(?:\{[^\r\n]*\})?[ \t]*(?:[\r\n]|$)$re$;
  html_element constant text := '(?:address|article|aside|base|basefont|blockquote|body|caption|center|col|colgroup|dd|details|dialog|dir|div|dl|dt|fieldset|figcaption|figure|footer|form|frame|frameset|h[1-6]|head|header|hr|html|iframe|legend|li|link|main|menu|menuitem|meta|nav|noframes|ol|optgroup|option|p|param|search|section|summary|table|tbody|td|tfoot|th|thead|title|tr|track|ul)';
  html_attributes constant text := $re$(?:[ \t]+[a-z_:][a-z0-9:._-]*(?:[ \t]*=[ \t]*(?:[^"'=<>`\u0001-\u0020]+|'[^']*'|"[^"]*"))?)*$re$;
  html_ends constant text[] := array['</(?:script|pre|style|textarea)>', '-->', '\?>', '>', '\]\]>'];

  -- The containers a line can stand in, and the leaf the deepest of them holds open.
  quote_block constant int := 1;
  item_block constant int := 2;
  footnote_block constant int := 3;
  typed_block constant int := 4;
  paragraph_leaf constant int := 5;
  code_leaf constant int := 6;
  fence_leaf constant int := 7;
  html_leaf constant int := 8;
  closed_leaf constant int := 9;

  -- What the last child of a block was, for the list markers that its text can hold back.
  after_none constant int := 0;
  after_other constant int := 1;
  after_paragraph constant int := 2;
  after_code constant int := 3;
  after_list constant int := 4;
  after_quote constant int := 5;

  -- Level 1 is the document; level n + 1 is a child of level n.
  depth int := 1;
  kind int[] := array_fill(0, array[101]);
  indent int[] := kind;
  colons int[] := kind;
  ask_from int[] := kind;
  typed_to int[] := kind;
  -- Typed blocks that follow each other in the levels are one run, which a line passes in one step.
  run_first int[] := kind;
  run_last int[] := kind;
  run_indent int[] := kind;
  run_colons int[] := kind;
  last_child int[] := kind;
  last_child_line int[] := kind;
  previous int[] := kind;
  previous_line int[] := kind;
  deepest_quote int[] := kind;
  typed_count int := 0;
  leaf int := 0;
  fence_char text;
  fence_width int;
  html_kind int;
  row_before text;
  row_before_below_text boolean;
  table_found boolean;
  table_below_text boolean;
  empty_item_passed boolean := false;

  -- The text split before each line that starts with ::: or ```. A turn of the loop reads the lines of one part after
  -- its first, and then the first line of the next part, or null at the end of the text.
  parts text[];
  part_text text;
  next_text text;
  next_opening text;
  part_raw bytea;
  passes boolean;
  lines text[];
  n int := 0;
  size int := octet_length(markdown);
  raw bytea := convert_to(markdown, 'UTF8');
  has_cr boolean := position(E'\r'::bytea in raw) > 0;
  has_tab boolean;
  has_fence boolean := position('```'::bytea in raw) > 0;
  -- Lines that change no block: an empty line after the same empty line, and a line of code behind the same start.
  -- code_to and quoted_to keep how far they came, for the typed blocks around them, until a block opens or closes.
  blank_line text;
  code_start text;
  code_to int := 0;
  quoted_to int := 0;
  full_line text;
  line text;
  line_from int := 0;
  line_to int := 0;
  next_from int;
  tab_column int := -1;
  body text := '';
  width int := 0;
  lead text := '';
  rest text;
  head text;
  columns text[];

  level int;
  keep int;
  into_level int;
  taken boolean;
  settled boolean;
  interrupting boolean;
  own_paragraph boolean;
  found int;
  number text;
  used int;
  before int;
  before_line int;
  direct boolean;

  cut_from int[] := '{}';
  cut_to int[] := '{}';
  cuts int := 0;
  kept text[] := '{}';
begin
  if position(':::'::bytea in raw) = 0 then
    return public.search_text(markdown);
  end if;

  -- The usual text: no fence, HTML or front matter can hold an ask, and each ::: starts a line, by turns one that opens an
  -- ask and one of three colons, which closes it. Every second part stays.
  if not (has_cr or has_fence) and position('~~~'::bytea in raw) + position('<'::bytea in raw) = 0
      and ltrim(left(markdown, 4), E'\uFEFF') not like '---%' then
    parts := string_to_array(E'\n' || markdown, E'\n:::');
    passes := cardinality(parts) % 2 = 1;
    for part in 1 .. cardinality(parts) loop
      exit when not passes;
      if part % 2 = 1 then
        passes := left(parts[part], 1) in ('', E'\n');
        kept[part / 2 + 1] := parts[part];
      else
        rest := rtrim(split_part(parts[part], E'\n', 1), blanks);
        passes := rest ~ '^ask(?:\{|$)' and rest ~ opens and strpos(parts[part], ':::') = 0;
      end if;
    end loop;
    if passes then
      rest := array_to_string(kept, E'\n');
      if position(':::'::bytea in convert_to(rest, 'UTF8')) = 0 then
        return public.search_text(right(rest, -1));
      end if;
    end if;
    kept := '{}';
  end if;

  if not at_cut and (strpos(markdown, ':::ask') = 0 or markdown !~ ask_line)
      or at_cut and markdown !~ (ask_line || '|' || markers || ':::[^\r\n]*$') then
    return public.search_text(markdown);
  end if;

  has_tab := position(E'\t'::bytea in raw) > 0;
  -- A line that CRLF ends keeps two carriage returns, one that CR ends keeps one.
  body := case when has_cr then replace(replace(markdown, E'\r', E'\r\n'), E'\r\n\n', E'\r\r\n') else markdown end;
  if left(body, 1) = E'\uFEFF' then
    body := right(body, -1);
    line_from := 3;
  end if;
  if body ~ '^---[ \t\r]*(?:\n|$)' then
    head := substring(body from '^[^\n]*\n(?:(?!---[ \t\r]*(?:\n|$))[^\n]*\n)*---[ \t\r]*(?:\n|$)');
    if head is not null then
      body := right(body, -length(head));
      line_from := line_from + octet_length(case when has_cr then replace(head, E'\r\n', E'\n') else head end);
    elsif at_cut then
      body := substring(body from '[^\n]*$');
      line_from := size - octet_length(body);
    else
      return public.search_text(markdown);
    end if;
  end if;
  body := E'\n' || body;
  parts := string_to_array(case when has_fence then replace(body, E'\n```', E'\n:::\n```') else body end, E'\n:::');
  body := '';
  next_text := parts[1];

  for part in 1 .. cardinality(parts) loop
    part_text := next_text;
    next_text := case when starts_with(parts[part + 1], E'\n```') then right(parts[part + 1], -1) else ':::' || parts[part + 1] end;
    next_opening := split_part(next_text, E'\n', 1);
    rest := right(part_text, -strpos(part_text, E'\n'));
    part_raw := convert_to(rest, 'UTF8');
    -- The next opening ends every quote, item and footnote before it, unless it can be text of a paragraph. So where no
    -- other colons, fence or HTML stand before it, the lines before it change nothing.
    passes := leaf <> html_leaf
      and (depth = 1 or kind[depth] = typed_block and run_first[depth] = 2)
      and position(':::'::bytea in part_raw) = 0
      and case when leaf = fence_leaf then strpos(rest, repeat(fence_char, 3)) = 0
        else (position('<'::bytea in part_raw) + position('```'::bytea in part_raw) + position('~~~'::bytea in part_raw) = 0
            or rest !~ '(?:^|\n)[ \t]*(?:<|```|~~~)')
          and (coalesce(next_opening, '') !~ '^(?::::\r*$|`+[^`]+`)'
            or next_opening like ':%' and depth > 1 and run_colons[depth] = 3)
        end;
    lines := array[next_opening];
    if strpos(part_text, E'\n') = 0 then
      rest := '';
    elsif passes then
      rest := rest || E'\n';
    else
      lines := case when rest = '' then array[''] else string_to_array(rest, E'\n') end || next_opening;
      rest := '';
    end if;
    -- In a fence the next opening is code as well, unless it closes the fence or a typed block. The last is read below,
    -- since a cut can have left it unfinished.
    if passes and leaf = fence_leaf and part + 1 < cardinality(parts) then
      head := rtrim(next_opening, E' \t\r');
      lead := left(head, 1);
      if (ltrim(head, lead) <> '' or octet_length(head) < case when lead = fence_char then fence_width
          when lead = ':' and depth > 1 then run_colons[depth] else size + 1 end) then
        rest := rest || next_opening || E'\n';
        lines := '{}';
      end if;
    end if;
    if rest <> '' then
      n := n + 1;
      line_from := line_from + octet_length(case when has_cr then replace(rest, E'\r\n', E'\n') else rest end);
      leaf := case when leaf = fence_leaf then leaf else 0 end;
      blank_line := null;
      code_start := null;
    end if;

    for at in 1 .. cardinality(lines) loop
      n := n + 1;
      full_line := lines[at];
      next_from := line_from + octet_length(full_line) + case when has_cr and full_line like E'%\r' then 0 else 1 end;
      if rtrim(full_line, E' \t\r') = blank_line then
        quoted_to := line_from + octet_length(rtrim(full_line, E'\r'));
        line_from := next_from;
        continue;
      elsif starts_with(full_line, code_start) and strpos(full_line, ':::') + strpos(full_line, '```') + strpos(full_line, '~~~') = 0
          and octet_length(rtrim(full_line, E' \t\r')) > octet_length(code_start) then
        code_to := line_from + octet_length(rtrim(full_line, E'\r'));
        last_child_line[depth] := n;
        line_from := next_from;
        continue;
      end if;

      taken := full_line is null;
      if taken then
        keep := case when at_cut or depth = 1 or kind[2] <> typed_block then 1 else run_last[2] end;
      else
        line := rtrim(full_line, E'\r');
        line_to := line_from + octet_length(line);
        line_from := next_from;
        if has_tab then
          tab_column := -1;
          head := substring(left(line, 1000) from $re$^(?:[ \t>*+.)0-9-]|\[\^(?:[^][\\]|\\.)*\]:)*$re$);
          if strpos(head, E'\t') > 0 then
            columns := string_to_array(head, E'\t');
            rest := columns[1];
            for column_number in 2 .. cardinality(columns) loop
              tab_column := octet_length(rest);
              rest := rest || repeat(' ', 4 - tab_column % 4) || columns[column_number];
            end loop;
            line := rest || right(line, -length(head));
          end if;
        end if;
        body := ltrim(line, blanks);
        width := octet_length(line) - octet_length(body);
        lead := left(body, 1);

        keep := depth;
        level := 2;
        while level <= depth and (body <> '' or level <= deepest_quote[depth]) loop
          if kind[level] = quote_block then
            if lead <> '>' or width > 3 then
              keep := level - 1;
              exit;
            end if;
            rest := right(body, -1);
            body := ltrim(rest, blanks);
            width := greatest(0, octet_length(rest) - octet_length(body) - 1);
            lead := left(body, 1);
          elsif body = '' then
            null;
          elsif kind[level] = typed_block then
            typed_to[level] := line_to;
            if lead = ':' and ltrim(rtrim(body, blanks), ':') = ''
                and octet_length(rtrim(body, blanks)) >= run_colons[run_last[level]] then
              rest := rtrim(body, blanks);
              for inner_level in level .. run_last[level] loop
                if octet_length(rest) >= colons[inner_level] and width - run_indent[inner_level] + indent[inner_level] < 4 then
                  typed_to[inner_level] := line_to;
                  keep := inner_level - 1;
                  taken := true;
                  exit;
                end if;
              end loop;
              exit when taken;
            end if;
            level := run_last[level];
            width := greatest(0, width - run_indent[level]);
          elsif kind[level] = footnote_block then
            if width < 4 then
              keep := level - 1;
              exit;
            end if;
            width := width - 4;
          else
            if width < indent[level] or empty_item_passed then
              keep := level - 1;
              exit;
            end if;
            width := width - indent[level];
          end if;
          level := level + 1;
        end loop;

        if keep = depth and not taken then
          if body = '' and kind[depth] = item_block and last_child[depth] = after_none then
            empty_item_passed := true;
          end if;
          if leaf = fence_leaf or leaf = code_leaf and (body = '' or width > 3) then
            if body = '' then
              blank_line := rtrim(full_line, E' \t\r');
            elsif leaf = fence_leaf and width < 4 and lead = fence_char
                and ltrim(rtrim(body, blanks), fence_char) = '' and octet_length(rtrim(body, blanks)) >= fence_width then
              leaf := 0;
              code_start := null;
            else
              code_start := left(full_line, octet_length(full_line) - octet_length(ltrim(full_line, E' \t>')));
              last_child_line[depth] := n;
            end if;
            continue;
          elsif leaf = html_leaf then
            if coalesce(body ~* html_ends[html_kind], body = '') then
              leaf := 0;
            end if;
            continue;
          end if;
        end if;
      end if;

      into_level := keep;
      settled := false;
      interrupting := leaf = paragraph_leaf;
      own_paragraph := interrupting and keep = depth;
      loop
        found := 0;
        if taken or body = '' then
          null;
        elsif width > 3 then
          found := case when interrupting then -1 else code_leaf end;
        else
          if strpos('-*+_=0123456789', lead) > 0 then
            if own_paragraph and lead in ('-', '=') and ltrim(rtrim(body, blanks), lead) = '' then
              if not table_found then
                found := closed_leaf;
              elsif rtrim(body, blanks) = '-' then
                if table_below_text then
                  found := closed_leaf;
                else
                  own_paragraph := false;
                  interrupting := false;
                end if;
              end if;
            end if;
            if found = 0 and lead in ('-', '*', '_') and ltrim(translate(body, blanks, ''), lead) = ''
                and octet_length(translate(body, blanks, '')) > 2 then
              found := closed_leaf;
            end if;
            if found = 0 and lead not in ('_', '=') and into_level < 100 then
              number := case when lead not in ('-', '*', '+') then substring(body from '^([0-9]{1,9})[.)](?:[ \t]|$)') end;
              used := coalesce(octet_length(number), 0) + 1;
              rest := right(body, -used);
              head := ltrim(rest, blanks);
              if number is not null or lead in ('-', '*', '+') and (rest = '' or octet_length(head) < octet_length(rest)) then
                found := item_block;
                if head = '' or number <> '1' then
                  if own_paragraph then
                    found := 0;
                  else
                    level := into_level;
                    before := last_child[level];
                    before_line := last_child_line[level];
                    direct := before <> after_none;
                    while before = after_none and level > 1 loop
                      before := previous[level];
                      before_line := previous_line[level];
                      level := level - 1;
                    end loop;
                    if before = after_paragraph and not direct and n - before_line <= 1 then
                      found := 0;
                    elsif before = after_code then
                      found := 0;
                      for row_number in before_line + 1 .. n - 1 loop
                        if btrim(coalesce(lines[at - n + row_number], ':::'), case when direct then E' \t\r>' else E' \t\r' end) <> '' then
                          found := item_block;
                          exit;
                        end if;
                      end loop;
                    end if;
                  end if;
                end if;
              end if;
            end if;
          elsif lead = '>' then
            if into_level < 100 then
              found := quote_block;
            end if;
          elsif lead = ':' then
            if body like ':::_%' then
              rest := rtrim(ltrim(body, ':'), blanks);
              if rest !~ opens then
                found := closed_leaf;
              elsif typed_count < 32 and into_level < 100 then
                found := typed_block;
              end if;
            elsif body ~ '^::?[A-Za-z0-9_-]' and (body like '::%' or strpos(body, '{') > 0) then
              found := closed_leaf;
            end if;
          elsif lead = '#' then
            if body ~ '^#{1,6}(?:[ \t]|$)' then
              found := closed_leaf;
            end if;
          elsif lead in ('`', '~') then
            used := octet_length(body) - octet_length(ltrim(body, lead));
            if used > 2 and (lead = '~' or strpos(right(body, -used), '`') = 0) then
              found := fence_leaf;
            end if;
          elsif lead = '[' then
            head := substring(body from $re$^\[\^(?:[^][\\]|\\.)*\]:$re$);
            if head !~ '^\[\^[ \t]*\]:$' and into_level < 100 then
              found := footnote_block;
            end if;
          elsif lead = '<' and (width = 0 or tab_column < octet_length(line) - octet_length(body) - width) then
            html_kind := case
              when body ~* '^<(?:script|pre|style|textarea)(?:\s|/?>|$)' then 1
              when body like '<!--%' then 2
              when body like '<?%' then 3
              when body ~ '^<![A-Za-z]' then 4
              when body like '<![CDATA[%' then 5
              when body ~* ('^<(?:/ *)?' || html_element || '(?: |/?>|$)') then 6
              when body ~* ('^<(?:/ *)?' || html_element || html_attributes || ' */?> *$') then 6
              when not interrupting and body ~* ('^<(?:(?:/ +)?[a-z][a-z0-9-]*' || html_attributes || '|/[a-z][a-z0-9-]*) */?> *$')
                and body !~* '^</? *(?:script|style|pre)(?![a-z0-9-])' then 7
              else 0 end;
            if html_kind > 0 then
              found := case when coalesce(body ~* html_ends[html_kind], false) then closed_leaf else html_leaf end;
            end if;
          end if;
          if found = 0 then
            found := case when interrupting then -1 else paragraph_leaf end;
          end if;
        end if;

        if found = -1 then
          if own_paragraph and not table_found then
            table_below_text := row_before_below_text;
            if width < 4 and body !~ '[^-|: \t]'
                and body ~ '^\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*(?:\|[ \t]*)?$' and body ~ '[^-]' then
              head := regexp_replace(regexp_replace(btrim(row_before, blanks), '\\.', 'x', 'g'), '^\|', '');
              table_found := regexp_count(body, '-+')
                = octet_length(head) - octet_length(replace(head, '|', '')) + case when head ~ '(?:^|\|)[ \t]*$' then 0 else 1 end;
              if table_found then
                last_child[depth] := after_other;
              end if;
            end if;
          end if;
          row_before := case when width < 4 then body else '' end;
          row_before_below_text := true;
          last_child_line[depth] := n;
          exit;
        end if;

        if not settled then
          settled := true;
          leaf := 0;
          code_start := null;
          blank_line := case when body = '' then rtrim(full_line, E' \t\r') end;
          if code_to + quoted_to > 0 then
            for outer_level in 2 .. depth loop
              typed_to[outer_level] := greatest(typed_to[outer_level], code_to, case when outer_level < deepest_quote[depth] then quoted_to end);
            end loop;
            code_to := 0;
            quoted_to := 0;
          end if;
          for closing in keep + 1 .. depth loop
            if kind[closing] = typed_block then
              typed_count := typed_count - 1;
              if closing > keep + 1 and kind[closing - 1] = typed_block then
                typed_to[closing] := typed_to[closing - 1];
              end if;
              if ask_from[closing] >= 0 then
                while cuts > 0 and cut_from[cuts] > ask_from[closing] loop
                  cuts := cuts - 1;
                end loop;
                if cuts = 0 or cut_to[cuts] <= ask_from[closing] then
                  cuts := cuts + 1;
                  cut_from[cuts] := ask_from[closing];
                  cut_to[cuts] := case when full_line is null and at_cut then size else typed_to[closing] end;
                end if;
              end if;
            end if;
          end loop;
          depth := keep;
          if kind[depth] = typed_block then
            run_last[run_first[depth]] := depth;
          end if;
        end if;
        exit when found = 0;
        interrupting := false;
        own_paragraph := false;

        if found >= paragraph_leaf then
          last_child_line[depth] := n;
          if found = paragraph_leaf then
            last_child[depth] := after_paragraph;
            table_found := false;
            row_before := body;
            row_before_below_text := false;
          elsif found = code_leaf and not (last_child[depth] = after_list
              or last_child[depth] = after_quote and (at = 1 or btrim(lines[at - 1], E' \t\r') <> '')) then
            last_child[depth] := after_code;
          else
            last_child[depth] := after_other;
            if found = fence_leaf then
              fence_char := lead;
              fence_width := used;
            end if;
          end if;
          leaf := case when found = closed_leaf then 0 else found end;
          exit;
        end if;

        depth := depth + 1;
        into_level := depth;
        kind[depth] := found;
        deepest_quote[depth] := case when found = quote_block then depth else deepest_quote[depth - 1] end;
        previous[depth] := last_child[depth - 1];
        previous_line[depth] := last_child_line[depth - 1];
        last_child[depth] := after_none;
        last_child[depth - 1] := case found when item_block then after_list when quote_block then after_quote else after_other end;
        if found = item_block then
          empty_item_passed := false;
          used := width + used;
          width := octet_length(rest) - octet_length(head);
          body := head;
          level := case when body = '' or width > 4 then 1 else width end;
          indent[depth] := used + level;
          width := width - level;
        elsif found = quote_block then
          rest := right(body, -1);
          body := ltrim(rest, blanks);
          width := greatest(0, octet_length(rest) - octet_length(body) - 1);
        elsif found = footnote_block then
          body := ltrim(right(body, -length(head)), blanks);
          width := 0;
        else
          typed_count := typed_count + 1;
          indent[depth] := width;
          colons[depth] := octet_length(body) - octet_length(ltrim(body, ':'));
          run_first[depth] := depth;
          run_indent[depth] := width;
          run_colons[depth] := colons[depth];
          if kind[depth - 1] = typed_block then
            run_first[depth] := run_first[depth - 1];
            run_indent[depth] := run_indent[depth - 1] + width;
            run_colons[depth] := least(run_colons[depth - 1], colons[depth]);
          end if;
          run_last[run_first[depth]] := depth;
          ask_from[depth] := case when rest ~ '^ask(?:\{|$)' then line_to - octet_length(body) else -1 end;
          typed_to[depth] := line_to;
          taken := true;
        end if;
        lead := left(body, 1);
      end loop;
    end loop;
  end loop;

  if at_cut and line_to = size and body like ':::%' and (cuts = 0 or cut_to[cuts] <= size - octet_length(body)) then
    cuts := cuts + 1;
    cut_from[cuts] := size - octet_length(body);
    cut_to[cuts] := size;
  end if;
  if cuts = 0 then
    return public.search_text(markdown);
  end if;
  used := 0;
  for cut in 1 .. cuts loop
    kept[cut] := convert_from(substring(raw from used + 1 for cut_from[cut] - used), 'UTF8');
    used := cut_to[cut];
  end loop;
  return public.search_text(array_to_string(kept, '') || convert_from(substring(raw from used + 1), 'UTF8'));
end
$fn$;

-- Main's rule.
create or replace function pg_temp.ask_main(markdown text) returns text
language sql immutable parallel safe strict as $$
  select public.search_text(regexp_replace(markdown, '(?s):::ask\{.*?:::', '', 'g'))
$$;
-- The reranker's text of one item, with its head, before this change (main) and after it.
create or replace function pg_temp.rr_before(head text, markdown text) returns text
language sql immutable parallel safe as $$
  select head || E'\n' || pg_temp.ask_main(regexp_replace(
           case when length(left(markdown, 65537)) > 65536 then regexp_replace(left(markdown, 65536), ':{3,}ask.*$', '') else markdown end,
           '(:::plan_task)[ \t]*\{[^\r\n]*', '\1', 'g'))
$$;
create or replace function pg_temp.rr_after(head text, markdown text) returns text
language sql immutable parallel safe as $$
  select head || E'\n' || pg_temp.ask_scan(regexp_replace(left(markdown, 65536), '(:::plan_task)[ \t]*\{[^\r\n]*', '\1', 'g'),
                                           length(left(markdown, 65537)) > 65536)
$$;
-- The words of a text joined by single spaces, as the reranker's passages join them.
create or replace function pg_temp.words(t text) returns text
language sql immutable parallel safe as $$
  select btrim(regexp_replace(t, '[[:space:]]+', ' ', 'g'))
$$;
-- Each call that reads a text, or takes its asks out, catches its own error: an error message can quote a text, so
-- none reaches the output. A text that could not be read gives chr(1); a step that failed gives null, and is counted.
create or replace function pg_temp.read_spec(i public.issues) returns text
language plpgsql as $$
begin
  return public.issue_embedding_spec(i.key);
exception when others then
  return chr(1);
end $$;
create or replace function pg_temp.read_version(v public.artifact_versions) returns text
language plpgsql as $$
begin
  return coalesce(v.markdown, public.artifact_version_text(v.artifact_id, v.number));
exception when others then
  return chr(1);
end $$;
create or replace function pg_temp.safe_scan(markdown text) returns text
language plpgsql as $$
begin
  return pg_temp.ask_scan(markdown, false);
exception when others then
  return null;
end $$;
create or replace function pg_temp.safe_main(markdown text) returns text
language plpgsql as $$
begin
  return pg_temp.ask_main(markdown);
exception when others then
  return null;
end $$;
create or replace function pg_temp.safe_rerank(after boolean, head text, markdown text) returns text
language plpgsql as $$
begin
  return pg_temp.words(case when after then pg_temp.rr_after(head, markdown) else pg_temp.rr_before(head, markdown) end);
exception when others then
  return null;
end $$;
-- One pass over the texts of one kind that hold ':::ask': each issue's specification, the newest version of each
-- project document, or each file text with a search item. Any error, or the time limit, ends only this kind, and
-- only its SQLSTATE is kept.
create or replace function pg_temp.count_kind(which text) returns jsonb
language plpgsql as $$
declare
  result jsonb;
begin
  with texts as (
    select 'issue' as kind, public.search_text(i.key) || ' ' || public.search_text(i.title) as head, t.markdown
      from public.issues i
     cross join lateral (select pg_temp.read_spec(i) as markdown offset 0) t
     where which = 'issue' and (strpos(t.markdown, ':::ask') > 0 or t.markdown = chr(1))
    union all
    select 'document', public.search_text(a.name) || ' ' || public.search_text(a.slug), t.markdown
      from public.artifacts a
      join public.document_search d on d.artifact_id = a.id
      join public.artifact_versions v on v.artifact_id = a.id and v.number = d.number
     cross join lateral (select pg_temp.read_version(v) as markdown offset 0) t
     where which = 'document' and a.kind = 'doc' and a.project_key is not null
       and (strpos(t.markdown, ':::ask') > 0 or t.markdown = chr(1))
    union all
    select 'file', public.search_text(a.name) || ' ' || public.search_text(a.slug), f.text
      from public.file_text f
      join public.artifacts a on a.id = f.artifact_id
     where which = 'file' and f.state = 'text'
       and exists (select from public.search_items s where s.kind = 'document' and s.id = f.artifact_id::text)
       and strpos(f.text, ':::ask') > 0
  ), timed as materialized (
    select kind, markdown = chr(1) as unread, octet_length(markdown) as bytes,
           length(markdown) - length(replace(markdown, E'\n', '')) + 1 as lines,
           clock_timestamp() as t0, case when markdown <> chr(1) then pg_temp.safe_scan(markdown) end as scanned,
           clock_timestamp() as t1, case when markdown <> chr(1) then pg_temp.safe_main(markdown) end as by_main,
           clock_timestamp() as t2, case when markdown <> chr(1) then pg_temp.safe_rerank(false, head, markdown) end as rb,
           clock_timestamp() as t3, case when markdown <> chr(1) then pg_temp.safe_rerank(true, head, markdown) end as ra,
           clock_timestamp() as t4
      from texts
  ), rows as (
    select kind, unread, bytes, lines, scanned is null or by_main is null or rb is null or ra is null as failed,
           scanned is distinct from by_main as changed, left(rb, 1600) is distinct from left(ra, 1600) as first_1600_changed,
           extract(epoch from t1 - t0) * 1000 as scan_ms, extract(epoch from t2 - t1) * 1000 as main_ms,
           extract(epoch from t3 - t2) * 1000 as rr_before_ms, extract(epoch from t4 - t3) * 1000 as rr_after_ms
      from timed
  ), good as (
    select * from rows where not unread and not failed
  )
  select jsonb_build_object(
    'kind', which,
    'texts_with_ask', (select count(*) from rows where not unread),
    'changed', (select count(*) from good where changed),
    'first_1600_changed', (select count(*) from good where first_1600_changed),
    'unread', (select count(*) from rows where unread),
    'failed', (select count(*) from rows where not unread and failed),
    'longest_ten', (select coalesce(jsonb_agg(jsonb_build_object('kind', kind, 'bytes', bytes, 'lines', lines,
                                                                 'new_ms', round(scan_ms::numeric, 2),
                                                                 'main_ms', round(main_ms::numeric, 2))), '[]')
                      from (select * from good order by bytes desc limit 10) x),
    'longest_fifty', (select coalesce(jsonb_agg(jsonb_build_object('bytes', bytes, 'before_ms', rr_before_ms, 'after_ms', rr_after_ms)), '[]')
                        from (select * from good order by bytes desc limit 50) x))
    into result;
  return result;
exception
  when query_canceled then
    return jsonb_build_object('kind', which, 'stopped', 'the time limit (' || sqlstate || ')');
  when others then
    return jsonb_build_object('kind', which, 'stopped', sqlstate);
end $$;

begin transaction isolation level repeatable read read only;
select set_config('transaction_timeout', '35min', true) is not null as transaction_limit
 where current_setting('server_version_num')::int >= 170000;
set local statement_timeout = '1min';
select pg_temp.ask_scan(E':::ask\nwarm\n:::\n', false) is not null as warmed;
select current_setting('server_version') as server_version, current_setting('server_version_num')::int >= 150000 as has_regexp_count;

-- The kinds one by one, at most 10 min each. \gset keeps each answer out of the output until the last statement.
set local statement_timeout = '10min';
select pg_temp.count_kind('issue') as issue_json \gset
select pg_temp.count_kind('document') as document_json \gset
select pg_temp.count_kind('file') as file_json \gset
set local statement_timeout = '1min';
with k as (select x from (values (:'issue_json'::jsonb), (:'document_json'::jsonb), (:'file_json'::jsonb)) v(x))
select jsonb_build_object(
  'per_kind', (select jsonb_agg(x - 'longest_ten' - 'longest_fifty' order by x->>'kind') from k),
  'longest_ten', (select coalesce(jsonb_agg(e order by (e->>'bytes')::bigint desc), '[]')
                    from (select e from k, jsonb_array_elements(coalesce(x->'longest_ten', '[]')) e
                           order by (e->>'bytes')::bigint desc limit 10) t),
  'rerank_fifty_longest', (select jsonb_build_object('texts', count(*), 'shortest_bytes', min((e->>'bytes')::bigint),
                                                     'longest_bytes', max((e->>'bytes')::bigint),
                                                     'before_total_ms', round(sum((e->>'before_ms')::numeric), 1),
                                                     'after_total_ms', round(sum((e->>'after_ms')::numeric), 1))
                             from (select e from k, jsonb_array_elements(coalesce(x->'longest_fifty', '[]')) e
                                    order by (e->>'bytes')::bigint desc limit 50) t)
)::text as asks;
rollback;
