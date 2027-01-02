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
def reject($name; $blocks): {name:$name,document:{type:"doc",content:$blocks},decision:{op:"reject",mark:"s1"}};
reject("reject-an-insert-in-a-paragraph"; [p("b1"; [("one "|t),("two "|s),("three"|t)]), p("b2"; ["end"|t])]),
reject("reject-the-whole-text-of-a-paragraph"; [p("b1"; ["one"|t]), p("b2"; ["two"|s]), p("b3"; ["three"|t])]),
reject("reject-an-insert-across-paragraphs"; [p("b1"; [("one"|t),(" two"|s)]), p("b2"; ["three"|s]), p("b3"; [("four "|s),("five"|t)])]),
reject("reject-an-insert-across-headings-of-two-levels"; [h("b1"; 1; [("one"|t),(" two"|s)]), h("b2"; 2; [("three "|s),("four"|t)])]),
reject("reject-two-headings-that-are-the-document"; [h("b1"; 1; ["one"|s]), h("b2"; 2; ["two"|s])]),
reject("reject-an-insert-across-headings-of-a-quote"; [quote("b1"; [h("b2"; 1; ["one"|s]), h("b3"; 2; [("two "|s),("three"|t)])])]),
reject("reject-the-headings-that-a-callout-holds"; [p("b1"; ["one"|t]), quote("b2"; [h("b3"; 1; ["two"|s]), h("b4"; 2; ["three"|s])])]),
reject("reject-an-insert-across-list-items"; [ul("b1"; [li("b2"; [p("b3"; [("one"|t),(" two"|s)])]), li("b4"; [p("b5"; ["three"|s]), ul("b6"; [li("b7"; [p("b8"; ["four"|t])])])])])]),
reject("reject-an-insert-across-cells"; [table("b1"; [[["A"|t],["B"|t],["C"|t]],[["one"|t],[("two"|t),(" three"|s)],[("four "|s),("five"|t)]]])]),
reject("reject-an-insert-at-two-places-of-a-header-row"; [table("b1"; [[[("A"|t),("1"|s)],[("b"|t),("x"|s)],[("y"|s),("c"|t)]],[["one"|t],["two"|t],["three"|t]]])]),
reject("reject-an-insert-across-rows"; [table("b1"; [[["A"|t],["B"|t]],[["one"|t],[("two"|t),(" three"|s)]],[["four"|s],[("five "|s),("six"|t)]],[["seven"|t],["eight"|t]]])]),
reject("reject-an-insert-into-a-table"; [p("b1"; [("one"|t),(" two"|s)]), table("b2"; [[["A"|s],["B"|s]],[[("one "|s),("two"|t)],["three"|t]]])]),
reject("reject-an-insert-into-the-last-cell-of-a-header-row"; [p("b1"; [("one"|t),(" two"|s)]), table("b2"; [[["A"|s],["B"|s]],[["three"|t],["four"|t]]])]),
reject("reject-an-insert-out-of-a-table"; [table("b1"; [[["A"|t],["B"|t]],[[("one"|t),(" two"|s)],["three"|s]]]), p("b2"; [("four "|s),("five"|t)])]),
reject("reject-an-insert-at-three-places"; [p("b1"; [("one"|t),(" two"|s),(" three"|t)]), p("b2"; [("four"|t),(" five"|s)]), p("b3"; [("six "|s),("seven"|t),(" eight"|s)])]),
reject("suggestion-insert-joins-into-a-typed-block"; [p("b1"; [("one"|t),(" two"|s)]), callout("c1"; [p("b2"; [("three "|s),("four"|t)])])]),
reject("suggestion-insert-joins-two-tables"; [table("b1"; [[["A"|t]],[[("one"|t),(" two"|s)]]]), table("b2"; [[[("B "|s),("C"|t)]],[["three"|t]]])]),
reject("suggestion-insert-leaves-a-shape-it-cannot-hold"; [code("b1"; [("one"|t),(" two"|s)]), p("b2"; [("three "|s),("four"|strong)])])
