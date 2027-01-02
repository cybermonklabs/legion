def t: {type:"text",text:.};
def s: {type:"text",text:.,marks:[{type:"proofSuggestion",attrs:{by:"user:alice",id:"s1",kind:"insert",content:""}}]};
def strong: {type:"text",text:.,marks:[{type:"strong",attrs:{marker:"*"}}]};
def p($id; $c): {type:"paragraph",attrs:{blockId:$id},content:$c};
def h($id; $level; $c): {type:"heading",attrs:{blockId:$id,id:"",level:$level},content:$c};
def code($id; $c): {type:"code_block",attrs:{blockId:$id,language:""},content:$c};
def li($id; $c): {type:"list_item",attrs:{blockId:$id,checked:null,label:"•",listType:"bullet",spread:false},content:$c};
def ul($id; $c): {type:"bullet_list",attrs:{blockId:$id,spread:false},content:$c};
def quote($id; $c): {type:"blockquote",attrs:{blockId:$id},content:$c};
def callout($id; $c): {type:"callout",attrs:{blockId:$id,kind:"note",title:"T"},content:$c};
def cell($kind; $id; $c): {type:$kind,attrs:{alignment:null,blockId:$id,colspan:1,colwidth:null,rowspan:1},content:[{type:"paragraph",attrs:{blockId:($id+"p")}} + (if $c == [] then {} else {content:$c} end)]};
def row($kind; $id; $cells): {type:(if $kind == "table_header" then "table_header_row" else "table_row" end),attrs:{blockId:$id},content:[$cells|to_entries[]|cell($kind; $id+"c\(.key)"; .value)]};
def table($id; $rows): {type:"table",attrs:{blockId:$id},content:[$rows|to_entries[]|row(if .key == 0 then "table_header" else "table_cell" end; $id+"r\(.key)"; .value)]};
def r: {type:"text",text:.,marks:[{type:"proofSuggestion",attrs:{by:"user:alice",id:"s1",kind:"replace",content:"x"}}]};
def with($mark): .marks = ([$mark] + (.marks // []));
def strongly: with({type:"strong",attrs:{marker:"*"}});
def commented: with({type:"proofComment",attrs:{by:"user:bob",id:"c9"}});
def linked($href): with({type:"link",attrs:{href:$href,title:null}});
def coded: with({type:"inlineCode",attrs:{}});
def ref($label): {type:"footnote_reference",attrs:{label:$label}};
def note($id; $label; $c): {type:"footnote_definition",attrs:{blockId:$id,label:$label},content:$c};
def accept($name; $with; $blocks): {name:$name,document:{type:"doc",content:$blocks},decision:({op:"accept",mark:"s1"} + (if $with == "" then {} else {with:$with} end))};
def wide($blocks): accept("suggestion-pads-tables-past-the-limit"; "2"; $blocks);
accept("suggestion-text-read-as-another-block"; "a `x\ny` b"; [h("b1"; 1; ["Body."|r])]),
accept("suggestion-leaves-blocks-read-otherwise"; "2"; [p("b1"; [("One"|t),ref("1")]), p("b2"; ["two"|r]), note("b3"; "1"; [p("b4"; ["three"|r])])]),
wide([table("b1"; [[["one"|r]] + [range(102)|[]]] + [range(99)|[[]]])]),
accept("accept-a-date-in-a-sentence"; "31. May"; [p("b1"; [("Due "|t),("30. May"|r),(" at noon."|t)])])+{asText:[0]},
accept("accept-a-date-at-the-start-of-a-sentence"; "31. May"; [p("b1"; [("30. May"|r),(" is the day."|t)])])+{asText:[0]},
accept("accept-a-date-for-a-whole-paragraph"; "31. May"; [p("b1"; ["30. May"|r])]),
accept("accept-a-heading-sign-in-a-heading"; "# two"; [h("b1"; 2; [("one "|t),("two"|r)])])+{asText:[0]},
accept("accept-a-quote-sign-in-a-cell"; "> 2"; [table("b1"; [[["A"|t]],[[("one "|t),("two"|r)]]])])+{asText:[0]},
accept("accept-a-dash-across-paragraphs"; "- 2"; [p("b1"; [("one "|t),("two"|r)]), p("b2"; [("three"|r),(" four"|t)])])+{asText:[0]}
