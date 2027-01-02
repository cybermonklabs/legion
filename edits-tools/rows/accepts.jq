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
accept("accept-words-in-a-paragraph"; "2"; [p("b1"; [("one "|t),("two"|r),(" three"|t)]), p("b2"; ["end"|t])]),
accept("accept-no-words-for-a-part"; ""; [p("b1"; [("one "|t),("two "|r),("three"|t)])]),
accept("accept-no-words-for-a-paragraph"; ""; [p("b1"; ["one"|t]), p("b2"; ["two"|r]), p("b3"; ["three"|t])]),
accept("accept-space-alone"; "  "; [p("b1"; [("one "|t),("two"|r),(" three"|t)])]),
accept("accept-words-with-space-at-their-ends"; " 2 "; [p("b1"; [("one"|t),("two"|r),("three"|t)]), p("b2"; ["end"|t])]),
accept("accept-words-under-marks"; "2 *3*"; [p("b1"; [{type:"text",text:"one ",marks:[{type:"strong",attrs:{marker:"*"}}]},("two"|r|strongly|commented),(" three"|t)])]),
accept("accept-words-under-a-comment-on-more"; "2"; [p("b1"; [("one "|t|commented),("two"|r|commented),(" three"|t)])]),
accept("accept-words-half-under-a-comment"; "2"; [p("b1"; [("one "|t),("two"|r|commented),(" three"|r),(" four"|t)])]),
accept("accept-another-address"; "https://b.example"; [p("b1"; [("see "|t),("https://a.example"|r|linked("https://a.example")),(" now"|t)])]),
accept("accept-words-under-a-link"; "there"; [p("b1"; [("see "|t),("here"|r|linked("https://a.example")),(" now"|t)])]),
accept("suggestion-cuts-a-link"; "b"; [p("b1"; [("see "|t),("https://"|t|linked("https://a.example")),("a.example"|r|linked("https://a.example"))])]),
accept("accept-blocks-for-a-paragraph"; "first\n\n- second\n- third"; [p("b1"; ["one"|t]), p("b2"; ["two"|r]), p("b3"; ["three"|t])]),
accept("accept-blocks-for-a-part"; "first\n\n- second"; [p("b1"; [("one "|t),("two"|r),(" three"|t)])]),
accept("accept-a-list-for-the-text-of-an-item"; "first\n\n- second"; [ul("b1"; [li("b2"; [p("b3"; ["one"|r]), ul("b4"; [li("b5"; [p("b6"; ["two"|t])])])]), li("b7"; [p("b8"; ["three"|t])])])]),
accept("accept-blocks-in-an-item-before-code"; "first\n\n> second"; [ul("b1"; [li("b2"; [p("b3"; [("one "|t),("two"|r)]), code("b4"; ["three"|t])])])]),
accept("accept-items-for-an-item"; "- first\n- second"; [ul("b1"; [li("b2"; [p("b3"; ["one"|r])]), li("b4"; [p("b5"; ["two"|t])])])]),
accept("accept-words-across-paragraphs"; "2"; [p("b1"; [("one "|t),("two"|r)]), p("b2"; ["three"|r]), p("b3"; [("four"|r),(" five"|t)])]),
accept("accept-words-for-two-paragraphs"; "2"; [p("b1"; ["one"|r]), p("b2"; ["two"|r]), p("b3"; ["three"|t])]),
accept("accept-blocks-across-paragraphs"; "first\n\n> second"; [p("b1"; [("one "|t),("two"|r)]), p("b2"; [("three"|r),(" four"|t)])]),
accept("accept-blocks-for-two-paragraphs"; "first\n\nsecond\n\nthird"; [p("b1"; ["one"|r]), p("b2"; ["two"|r]), p("b3"; ["three"|t])]),
accept("accept-words-across-headings-of-two-levels"; "2"; [h("b1"; 1; [("one"|t),(" two"|r)]), h("b2"; 2; [("three "|r),("four"|t)])]),
accept("accept-no-words-for-headings-of-two-levels"; ""; [h("b1"; 1; ["one"|r]), h("b2"; 2; ["two"|r]), p("b3"; ["three"|t])]),
accept("accept-words-across-items"; "2"; [ul("b1"; [li("b2"; [p("b3"; [("one"|t),(" two"|r)])]), li("b4"; [p("b5"; ["three"|r]), ul("b6"; [li("b7"; [p("b8"; ["four"|t])])])])])]),
accept("accept-blocks-across-items"; "first\n\n> second"; [ul("b1"; [li("b2"; [p("b3"; [("one"|t),(" two"|r)])]), li("b4"; [p("b5"; [("three"|r),(" four"|t)])])])]),
accept("accept-words-in-a-cell"; "2"; [table("b1"; [[["A"|t],["B"|t]],[["one"|r],["two"|t]]])]),
accept("accept-words-across-cells"; " 2 "; [table("b1"; [[["A"|t],["B"|t],["C"|t]],[["one"|t],[("two"|t),(" three"|r)],[("four "|r),("five"|t)]]])]),
accept("accept-words-across-rows"; "2"; [table("b1"; [[["A"|t],["B"|t]],[["one"|t],[("two"|t),(" three"|r)]],[["four"|r],[("five "|r),("six"|t)]]])]),
accept("accept-words-into-a-table"; "2"; [p("b1"; [("one"|t),(" two"|r)]), table("b2"; [[["A"|r],["B"|r]],[[("one "|r),("two"|t)],["three"|t]]])]),
accept("accept-words-out-of-a-table"; "2"; [table("b1"; [[["A"|t],["B"|t]],[[("one"|t),(" two"|r)],["three"|r]]]), p("b2"; [("four "|r),("five"|t)])]),
accept("suggestion-replacement-fits-nowhere"; "first\n\nsecond"; [table("b1"; [[["A"|t]],[["one"|r]]])]),
accept("accept-words-in-code"; "2\n"; [code("b1"; [("one "|t),("two"|r)]), p("b2"; ["end"|t])]),
accept("accept-a-line-in-code"; "2\n"; [code("b1"; [("one\n"|t),("two\n"|r),("three"|t)])]),
accept("accept-words-across-code-and-text"; "2\n"; [code("b1"; [("one "|t),("two"|r)]), p("b2"; [("three"|r),(" four"|t)])]),
accept("suggestion-joins-blocks"; "2"; [code("b1"; [("one"|t),(" two"|r)]), p("b2"; [("three "|r),("four"|strong)])]),
accept("suggestion-joins-into-a-typed-block"; "2"; [p("b1"; [("one"|t),(" two"|r)]), callout("c1"; [p("b2"; [("three "|r),("four"|t)])])]),
accept("accept-blocks-in-a-callout"; "first\n\nsecond"; [callout("c1"; [p("b1"; [("one "|t),("two"|r)]), p("b2"; ["three"|t])])]),
accept("accept-a-list-in-a-callout"; "first\n\n- second"; [callout("c1"; [p("b1"; [("one "|t),("two"|r)]), p("b2"; ["three"|t])])]),
accept("accept-the-callout-with-other-text"; ":::callout{#c1 kind=\"note\" title=\"T\"}\nsecond\n:::"; [callout("c1"; [p("b1"; ["one"|r])]), p("b2"; ["three"|t])]),
accept("suggestion-with-an-id-that-stands"; ":::callout{#c1 kind=\"note\" title=\"T\"}\nsecond\n:::"; [callout("c1"; [p("b1"; ["one"|t])]), p("b2"; ["three"|r])]),
accept("suggestion-empties-a-paragraph-of-an-item"; ""; [ul("b1"; [li("b2"; [p("b3"; ["one"|r]), code("b4"; ["two"|t])])])]),
accept("suggestion-empties-a-paragraph-of-a-quote"; ""; [quote("b1"; [p("b2"; ["one"|r]), p("b3"; ["two"|t])])]),
accept("suggestion-empties-a-callout"; ""; [callout("c1"; [p("b1"; ["one"|r])]), p("b2"; ["two"|t])]),
accept("suggestion-with-blocks-at-the-start-of-an-item"; "> first"; [ul("b1"; [li("b2"; [p("b3"; ["one"|r]), p("b4"; ["two"|t])])])]),
accept("suggestion-code-pipe-in-a-cell"; "`a\\|b`"; [table("b1"; [[["A"|t]],[["one"|r]]])]),
accept("suggestion-markdown-not-read"; "<div>\nx\n</div>"; [p("b1"; ["one"|r])]),
accept("accept-a-footnote-that-the-document-holds"; "2[^n]"; [p("b1"; [("one "|t),("two"|r),("n"|ref(.))]), note("b2"; "n"; [p("b3"; ["three"|t])])]),
accept("accept-a-link-definition"; " 2 [a]\n\n[a]: https://a.example"; [p("b1"; [("one"|t),("two"|r),("three"|t)])]),
accept("accept-frontmatter"; "---\na: b\n---\n\nfirst"; [p("b1"; ["one"|r]), p("b2"; ["two"|t])]),
accept("accept-words-that-open-a-list-in-a-heading"; "1. first"; [h("b1"; 2; [("one "|t),("two"|r)]), p("b2"; ["three"|t])])
