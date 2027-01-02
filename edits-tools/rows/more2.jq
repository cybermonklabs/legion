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
def task: .attrs.checked = false;
accept("suggestion-empties-a-paragraph-of-an-item"; ""; [ul("b1"; [li("b2"; [p("b3"; ["one"|r]), p("b4"; ["two"|t])])])]),
accept("suggestion-empties-a-footnote"; ""; [p("b1"; [("one"|t),ref("1")]), note("b2"; "1"; [p("b3"; ["two"|r])])]),
accept("suggestion-empties-the-text-of-a-task"; ""; [ul("b1"; [li("b2"; [p("b3"; ["one"|r]), code("b4"; ["two"|t])])|task])]),
accept("suggestion-with-blocks-at-the-start-of-a-task"; "> first"; [ul("b1"; [li("b2"; [p("b3"; ["one"|r]), p("b4"; ["two"|t])])|task])]),
accept("suggestion-with-blocks-a-footnote-cannot-hold"; "[^9]: x\n\n[^9]"; [p("b1"; [("one"|t),ref("1")]), note("b2"; "1"; [p("b3"; ["two"|r])])]),
accept("accept-no-words-for-the-headings-of-a-quote"; ""; [p("b1"; ["one"|t]), quote("b2"; [h("b3"; 1; ["two"|r]), h("b4"; 2; ["three"|r])])]),
accept("accept-no-words-for-the-last-paragraph"; ""; [p("b1"; ["one"|t]), p("b2"; ["two"|r])])
