package api

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Auth: authAny, Versions: onlyV2,
		Description: "Open an approval ask for a document's latest version, with an optional summary, and with include_verification for the issue's Verification document beside it (409 NO_VERIFICATION_DOCUMENT when it has none), each at its own current version; the answer reviews every document the ask names. include_verification is for the issue's spec alone: on any other document, the Verification document itself included, it is 409 NOT_SPEC_DOCUMENT. A document a human approved before carries that approval on the ask (approval.approved: version, at, by). An open ask follows later versions of any document it names and waits on its agent until this route hands the same row back to a human, save that an ask waiting on the human keeps its turn, quietly, over a version a settlement writes that holds the text the ask names, byte for byte or, for a version another renderer version stored or none stamped, as Dispatch renders that text now, or that differs from it only in the server-owned attributes of its ask blocks, each block agreeing with its ask, as the version a person's answer, resolve or decline writes does; a version a route writes (a named version, an upload, an edit) moves it to its agent whatever text it holds. Every answer carries coverage, one line per requirement of the issue's spec with no check, or the single line `the spec marks no requirements` for a spec that marks none (GET /api/v2/issues/{key}/coverage), and none at all for a spec every requirement of which has a check; it is empty for a document that is not a spec, never names a missing plan task, and a gap refuses nothing. A coverage read that fails answers coverage_unread true and records the request all the same. A request is 409 SPEC_FORM when a text of a covered document breaks the form of The Spec (DISPATCH_SPEC_ROOTS). A second definition of a term of the root's list of terms breaks it too. The refusal names each text and its rule. A version that the request names and the parser refuses is a finding of its document (rule unreadable). spec_form says what Dispatch read in a covered document. Its unread lists the approved versions under the root that Dispatch could not read while it made the term list." +
			"\n\n" +
			"include_verification selects the issue document with role verification. " +
			"For an older issue document without a stored role, Dispatch also accepts the reserved slug verification-md. " +
			"When coverage_unread is true, coverage contains no lines.\n\n" +
			"If either requested document has no settled version, the route returns 409 NO_VERSION. For a closed " +
			"issue the route returns 409 ISSUE_CLOSED before any other 409. It returns 409 " +
			"PLAN_APPROVED_BY_REVIEW for an issue plan. A plan review approves that plan. A project document " +
			"named plan.md is not an issue plan. The question is Approve <name> (version <N>)? for one document " +
			"or Approve <name> (version <N>) and <name> (version <N>)? for two. Dispatch appends summary when " +
			"supplied. A blank summary returns 400 SUMMARY_INPUT. Dispatch counts ask text against the cap using " +
			"the longest version numbers the question can name, each " +
			countInWords(len(strconv.FormatInt(maxApprovalVersion, 10)), "digit") + ". An oversized summary returns 400 " +
			"CAP_EXCEEDED and names summary. The first request omits ask.approval.approved when there is no prior " +
			"approval. Dispatch updates an open approval ask in place when a named document gets a later version. " +
			"It rewrites the question and emits ask.edited. The open request waits on the agent while any " +
			"requested_version is lower than its document's current version. Only the first move that leaves a " +
			"version pending since the request opened or returned to the human notifies followers. A preceding " +
			"thread reply does not suppress this notice. A later move carries quiet: true and notify: false until " +
			"the agent returns the request to the human. A person's answer, resolve, decline, close or reopen of an " +
			"ask writes one version, which changes only its block's state, answered_by and answered_at when that is " +
			"the version's whole change: a standing approval carries to it and the row keeps its turn, but a close " +
			"withdraws the row and its version carries no approval, until the reopen's carries it. If text that a " +
			"person was editing in the browser is settled into the same version, the approval does not carry, and " +
			"the request goes back to its agent. Dispatch reads the answers from their ask " +
			"records. An ask block with no backing record or valid copy does not qualify. The carry rejects " +
			"unreadable asks, ask attributes that disagree with their records, and repeated block IDs. It records " +
			"an approved review in the original approver's name in the same transaction. The reason explains the " +
			"carry and Dispatch emits artifact.approved. Whenever an approval request is open, the carried review records its ask_id. " +
			"Dispatch answers that request with Approve in the approver's name and emits ask.answered only when every named " +
			"document stands approved at its named version. A repeat request depends on " +
			"whose turn the open ask records. When a new version or a thread reply since the last hand-back " +
			"leaves the request waiting on the agent, another call returns it to the human. A changed summary or " +
			"an added document first rewrites the question and emits ask.edited. Omit summary to keep it. The " +
			"hand-back sets each requested_version to its current version and emits ask.handed_back. The " +
			"hand-back itself does not change edited_at. If the human already has the turn, repeating the summary " +
			"or omitting it returns 200 without changing the request. Adding a new follower can still emit " +
			"ask.follower_added. A different summary or an additional document returns 409 " +
			"APPROVAL_WAITS_ON_HUMAN and changes nothing while the human has the turn. Opening or handing back a " +
			"request returns 201. The response contains the resulting document approval, including waiting_on " +
			"while the approval awaits a response. The response reports coverage and, for a document in scope, " +
			"the form of The Spec.\n\n" +
			"DISPATCH_SPEC_ROOTS lists the root issue keys of The Spec, separated by commas. The form gate covers " +
			"a descendant issue's spec and Verification document under its nearest configured root. The gate also " +
			"covers the root's terms.md, whose slug is terms-md. The gate covers no other document of the root " +
			"itself. A nested root covers its own descendants. The enclosing root does not cover those " +
			"descendants. Dispatch checks each covered document at the version the request presents to the human. " +
			"With no open request, it checks the documents and versions this call names. With an open request, " +
			"Dispatch checks its recorded documents and versions and any documents this call adds. A statement " +
			fmt.Sprintf("must have %s. A prose sentence must have at most %d words. A procedure sentence "+
				"can give only one instruction. An instruction can have at most %d words. Two instructions produce an ",
				statementSentenceLimitText(specform.MaxSentences()), specform.MaxWords(), specform.MaxProcedureWords()) +
			"instructions finding. Each hard finding from ste-lint also breaks the form. Its rule is ste100- " +
			"followed by the linter rule name. The R25 reviewer checks what the R49 rules do not check.\n\n" +
			"The rules read requirement blocks and entry lines as statements. For a check block, they read the " +
			"claim and run procedure. Reference rules also read negative_control. The rules read component " +
			"purposes and term definitions. Dispatch reads the name in a component or interface heading and the " +
			"purpose in the next paragraph. In a components table it reads the Name and Purpose cells. A term " +
			"line under a Terms heading defines a term. Dispatch also checks misplaced term lines, headings that " +
			"resemble Terms, and ordinary paragraphs, list items and table rows under Terms. It does not check " +
			"ordinary prose outside these forms, such as an ordinary paragraph, heading, table or callout title." +
			"\n\n" +
			"Dispatch uses the document parser to read typed blocks, including in quotes, lists and callouts. " +
			"Text in a code block or table cell does not create a typed block. A Terms heading opens a Terms " +
			"section. Any heading at the same or a higher level closes it. The headings apply only within " +
			"their own block quote, list item, callout or footnote. The rules read the displayed " +
			"characters, including decoded character references. A hard break becomes a space. Sentence rules " +
			"read link text and image alternative text, not their addresses. Sentence and word counts and " +
			"ste-lint preserve inline code as code. A text is not a Markdown document. At a line start, Dispatch " +
			"treats a fence marker, its language word and a same-length closing run as spaces. It still checks " +
			"the text that follows. Three backticks inside a line can delimit inline code. At the start of a " +
			"line, three opening backticks make Dispatch count the following text as prose, not inline code. " +
			"Start the line with a word when an inline code span needs three opening backticks. " +
			"The reference rules read visible words " +
			"without the inline code markers. Putting a name or link in inline code does not exempt it.\n\n" +
			"Reference rules also check the address and title of every link and image. Address checks recognize " +
			"Dispatch links, pull request URLs and email addresses. They read addresses independently of adjacent " +
			"words. If the link text is one complete email address and the destination is mailto: followed by " +
			"that same address, Dispatch checks the visible text in context. This applies to the email-like part " +
			"of a Git remote. Other mailto: links are checked at the destination too. For an address without a " +
			"scheme, Dispatch reads backslashes as forward slashes. It resolves the address against the server " +
			"origin and against each dashboard page that displays the source document. Thus " +
			"/projects/ACME/documents/terms-md, projects/ACME/documents/terms-md and " +
			"../../projects/ACME/documents/terms-md can refer to the same project document. The dashboard " +
			"displays an issue spec on the issue page, the Spec tab and the Artifacts page. " +
			"The Spec tab is /issues/<KEY>/spec. The version picker opens the spec at /issues/<KEY>/artifacts/spec. " +
			"Relative paths from those pages can link to other artifacts, decisions, the Verification tab, the spec or its blocks. " +
			"Examples include artifacts/notes-md, decisions, verification, notes-md, terms-md, verification-md, " +
			"../decisions, ../spec and #b-x1. A role document appears on its tab and its Artifacts page. " +
			"The Verification tab is /issues/<KEY>/verification. " +
			"Other issue artifacts appear on their Artifacts pages. Project and agent artifacts each have one page. " +
			"Relative links such as terms-md and artifacts/terms-md can therefore name another artifact from the " +
			"Verification document. The server and client use the dashboard route list in " +
			"packages/contracts/src/dashboard-pages.json. An address breaks the rule if any of those resolutions " +
			"opens a record page. A fragment alone refers to the current document or one of its blocks. Record " +
			"pages include issue tabs, documents, asks, comments, messages and blocks. Both artifacts/<slug> and " +
			"artifact/<slug> can name an issue document. A path that opens no record, such as docs/guide or " +
			"../docs/guide from a spec, gives no Dispatch record finding. The same is true of an address on a " +
			"host that Dispatch does not recognize as its own. When the destination and the visible words name " +
			"the same record, the destination finding also reports any alternate word form, such as the issue key " +
			"or record ID. Links to distinct records produce distinct findings, including an issue and its spec. " +
			"A digit immediately after an autolink can form a different key in the visible text, so Dispatch " +
			"reports both records.\n\n" +
			"A cited footnote and the footnotes it cites form part of the citing text. Dispatch checks each " +
			"footnote once per document. It resolves a reference to an exact label first, then to the first label " +
			"that matches without case. It checks every definition of that label, even duplicates or case " +
			"variants. A finding can name an alternate label. The first text that refers to a footnote and takes " +
			"the relevant rule reports its finding. Dispatch processes document texts in order and term " +
			"definitions afterward. The finding names the footnote and counts the other texts that refer to it. " +
			"The sentences in a footnote count for every statement that cites it. The finding shows each " +
			"footnote's contribution. If Dispatch stops counting, it reports at least the count it found. For " +
			"ste100-synonym-rotation, Dispatch reports the footnote that contains two verbs for the same action. " +
			"If the verbs appear only across a text and its footnotes, the finding belongs to that text. A shared " +
			"footnote with both verbs produces one finding. A definition can consist entirely of a cited " +
			"footnote.\n\n" +
			"To count as a sentence, a span must contain a word with a letter. A period, exclamation point or " +
			"question mark ends a sentence before white space or the end of text. Closing quotes or brackets can " +
			"follow the stop. A stop inside a word, such as in 1.5 or terms.md, does not end a sentence. Dispatch " +
			"counts an initialism of single letters, such as U.S., e.g. or i.e., as one word. " +
			"It does not count the final period of that initialism as a sentence break before a space. " +
			"Write the initialism in full at a sentence end. Inline code does " +
			"not end a sentence. A stop within a word directly before a capital letter gives stop-no-space. The " +
			"finding identifies the word and says that Dispatch cannot find the end of the sentence. " +
			"A URL that starts with a scheme and two slashes, or with `www.`, counts " +
			"as one word and only an ending stop can end its sentence. No stop inside a URL breaks stop-no-space. " +
			"Dispatch can count a stop before a closing quote as a sentence break even when ste-lint does not. " +
			"Dispatch can then report ste100-long-sentence because ste-lint counts the two sentences as one. Put " +
			"the stop after the closing quote so both use the same sentence break. Use inline code for quoted " +
			"literal stops that must not split the " +
			"sentence. Inline code contributes no words to the sentence limit. A period in an abbreviation such " +
			"as etc. or after a list number in running prose can end a sentence. Spell out abbreviations or put " +
			"their literal forms in inline code. Write the steps with words. The checks are designed for English. " +
			"The reviewer checks other languages.\n\n" +
			"A person reviews changes to internal/dispatch/specform/instruction-verbs.txt as changes to the " +
			"instruction rule. No test derives this list from skills or procedures.\n\n" +
			fmt.Sprintf("A procedure sentence may give one instruction of at most %d words. A descriptive sentence may have "+
				"at most %d words. The rule recognizes a verb from the reviewed instruction-verbs.txt list with no ",
				specform.MaxProcedureWords(), specform.MaxWords()) +
			"comma after the verb. Its object must start with the, a, an, each, every, all, any, both, no, its, " +
			"their, this, these, those, it, them, or inline code. Inline code can be the object but contributes " +
			"no words to the instruction limit. If a sentence begins with a recognized condition, the rule starts " +
			"looking for the instruction after its first comma. After the first object's start, a comma or and, " +
			"or or then can introduce a second instruction. Two verbs before the same object, such as Push and " +
			"hold the switch, do not count as two instructions. A word not on the verb list is not an instruction " +
			"verb. The rule treats a listed word as a noun if its object phrase is followed by an auxiliary or a " +
			"recognized verb ending in s or ed. For example, output is a noun in the input and output the tool " +
			"writes. A procedure that describes a program takes the descriptive sentence limit. The reviewer " +
			"checks six limitations of the instruction rule. An unlisted verb does not start an instruction. A " +
			"relative-clause marker stops the search for more instructions in that sentence. A list of actions " +
			"before a condition's first comma can change the count. Put the condition in its own sentence. A " +
			"listed noun after a separator can look like a verb if it has no clause. Add that to distinguish such " +
			"a clause when its verb does not have a recognized inflection. A verb followed by an object start " +
			"outside the list does not start an instruction. The descriptive word limit then applies, and " +
			"Dispatch does not check for a second instruction. If a cycle of linked footnotes uses two verbs for " +
			"the same action, Dispatch reports it once at the first footnote in the order it judges them.\n\n" +
			"A link to a Dispatch record or the name of an incident, pull request or person breaks the form. Pull " +
			"request names include #<n>, pull request number <n>, <owner>/<repo>#<n> and a pull request URL. The " +
			"URL host must be github.com or `www.github.com`, regardless of case. Incident names include incident " +
			"#<n>, incident number <n>, a key such as `INC-<n>` and an incident date. The word incident before any " +
			"`<PREFIX>-<n>` key also names an incident. A bare number after pull request or incident is a count, " +
			"not a name. The findings list the recognized forms.\n\n" +
			"Dispatch builds a registered person's name from the ordered parts of the local part of their email. " +
			"It needs at least two parts with at least three letters each. In text, each part must start with a " +
			"capital letter and match a whole word. Parts of different people's names do not combine. Each part " +
			"must be a whole word. A word from an approved component name or term excludes that part of a " +
			"person's name. The exemption comes from previously approved text, not from the document under " +
			"review. Use the approved name of the system. For those name exemptions, Dispatch reads the latest " +
			"approved versions of the other covered documents under the root. It reads their version text in one " +
			"database statement and the parsing work grows with the text. In one measurement on a loaded " +
			"machine, a judgment took 0.8 s of CPU time with 1,000 approved documents of 100 statements each. " +
			"The name check does not normalize a composed letter and the same letter with a combining mark. " +
			"The reviewer checks these name variants. " +
			"The final domain label of an email address consists of letters and can include combining marks after " +
			"its first letter. An address like checker@v1.2.3 does not qualify. A handle starts with @ followed " +
			"by a letter. A trailing slash or @ makes it something other than a handle. Inline code does not " +
			"exempt a handle. For example, @media and @import produce person findings. Write the system name " +
			"without the @ sign to avoid a handle finding. A bare issue key in a " +
			"known Dispatch project and a bare UUID give dispatch-link findings even when no record has that key " +
			"or ID. A token like UTF-8 or SHA-256 names no issue unless it is an issue key of a known project. " +
			"Describe an ID by its purpose instead of writing its value. The reference rules also check term " +
			"names as kind term.\n\n" +
			"A key, ID or name must be a whole word. Unicode letters, combining marks, decimal digits and " +
			"connector punctuation such as underscore continue the word. Thus #12abcd and #12é are not pull " +
			"request names. An adjacent @ can continue a handle from either side. A slash can continue it on the " +
			"right, so @types/node is not a handle. A period, hyphen or slash before owner/repo#<n> makes it part " +
			"of a longer path. The owner must start with a letter or digit. A period or hyphen before a pull " +
			"request URL's host makes it part of a longer host name. A slash before an email-like address makes " +
			"it part of a longer address. A colon followed by path text makes it a remote path. If the colon " +
			"instead ends the text or is followed by white space, a closing mark, comma, semicolon, exclamation " +
			"point or question mark, the address still names a person. A closing mark is a closing bracket, " +
			"a closing curly quote, or a straight quote that no path character follows. A straight closing quote ends the address " +
			"only if no path character follows the quote. A full stop after that quote counts as a path " +
			"character. A remote command with a complete email-like user and host but no path can give a person " +
			"finding. A colon alone, or a colon followed by a question mark, does not exempt it. Email addresses " +
			"can include adjacent letters, marks, digits and connector punctuation in their parts. A digit or " +
			"connector punctuation immediately after the domain prevents a match. A word character before @ " +
			"prevents a handle match. Dispatch keys and IDs, pull request numbers, and the owner and repository " +
			"of a GitHub reference use ASCII. A color written as a hash followed only by digits, such as #123 or " +
			"#000000, looks like a pull request number. Write its color name instead. A neighboring letter in a " +
			"script without inter-word spaces can make a name part of a longer word. The R25 reviewer checks " +
			"those cases. For Unicode format characters, Dispatch checks the text both with the characters " +
			"removed and with spaces in their place. It reports recognized names and quotes their original " +
			"characters. Overlapping matches of the same rule are reported once.\n\n" +
			"A term has one definition, and that definition must have one sentence. Sentences in its footnotes " +
			"count. The finding identifies the footnote text as a source of extra sentences and advises putting " +
			"that text in the one sentence or removing the footnote. An abbreviation with a stop before a space " +
			"can end a sentence. Spell it out when it would split the definition.\n\n" +
			"A Terms section at any level defines a term with a bullet: bold term, colon, space and definition. " +
			"It cannot add a second definition of a listed term. Other paragraphs, list items and table rows " +
			"under Terms give term-line. Move notes and examples outside Terms. Put a decision block above Terms. " +
			"After the decision, write the chosen definition under Terms. The finding identifies the line and " +
			"gives these instructions. Only the displayed text Terms opens a Terms section. A different case or a " +
			"trailing colon gives terms-heading. Emphasis and inline code do not change the displayed heading " +
			"text. A term-shaped bullet outside Terms does not define a term. This includes bullets of quotes, " +
			"lists, callouts, decision blocks and footnotes that are outside Terms. Code blocks and table cells " +
			"do not contain term bullets for this rule. A term-shaped bullet outside Terms gives " +
			"term-second-definition of kind term_line only if its name already has a definition in the list or " +
			"under Terms in a document of this request. Request order does not change whether the bullet " +
			"conflicts. The finding identifies the defining document. Change the bullet's form if it is not a " +
			"definition. Otherwise use the existing definition, or revise it in the document where it is defined. " +
			"Two such bullets with no known definition do not break this rule. The rule checks definitions known " +
			"to the current judgment. An approvable definition added later can cause an earlier term-shaped " +
			"bullet to fail at its next request. The reviewer checks definitions written in ordinary prose and " +
			"terms used with a different meaning. The term name is its displayed bold text. Inline code does not " +
			"change the name. After Unicode NFKC case folding, only ASCII letters a to z, ASCII digits, spaces " +
			"and hyphens are permitted. At least one letter or digit is required. A term-name finding lists " +
			"offending characters and their code points. Full-width letters and ligatures can fold to permitted " +
			"letters. Confusable letters from another script, angled brackets and apostrophes do not pass.\n\n" +
			"A settled version can contain Markdown that the current parser cannot read. For example, an older " +
			"release or a browser edit that nests a footnote in a callout inside a list item can store such a " +
			"version. Settlement renders the editor tree without reading that Markdown back. The finding names " +
			"the document and its version. The approval request, the Approve action and dispatch spec-form all " +
			"report it. An unreadable latest approved version from another document under the root does not block " +
			"a request that defines no terms. Dispatch lists it in unread, including when the read names that " +
			"document. If the request defines a term and does not also name the unreadable document, it gives an " +
			"unreadable finding of kind document that names the other document and its version. Unreadable " +
			"approved text supplies no system names or terms. The unread line says that the list can omit its " +
			"terms. Write a readable version and request approval of it. The form gate refuses to approve an " +
			"unreadable covered version. A version approved before it was under a root or by an earlier release " +
			"without the gate can still appear in unread. Request headers and cards do not run a new form " +
			"judgment. A refusal shows the unread lines. If two unreadable approved documents contain " +
			"definitions, each can block repairs to the other's definitions. First request approval of a readable " +
			"version of one document with no definition. The finding gives this instruction. For join order, " +
			"Dispatch treats an unreadable older approved version as having no terms. Another approved definition " +
			"can then govern the term without a new approval. A new request to approve the displaced definition " +
			"can fail until the governing document drops the term in an approved version. An unreadable older " +
			"approved version affects join order but does not cause an unreadable refusal. A new version does not " +
			"repair the older version. When Dispatch encounters such an older version while ordering definitions, " +
			"unread includes a line explaining that it affects only the order.\n\n" +
			"The root's term list reads Terms from the latest approved version of each covered document, " +
			"including the root's terms.md. The spec-form read returns the complete list. This approval route " +
			"returns the number of terms in spec_form.terms. Dispatch compares term names using Unicode NFKC case " +
			"folding. It collapses whitespace and removes default-ignorable characters, such as a zero-width " +
			"space or a soft hyphen. The list shows one definition per term. The root's terms.md takes " +
			"precedence. Otherwise the earliest definition to join wins. For each definition, compare two times. " +
			"One is when its issue last entered the root. The other is the first approval of the earliest version " +
			"that contains the term with no gap in later approved versions. The definition joins at the later " +
			"time. A later edit to an existing definition does not change its join time. Dispatch reconstructs " +
			"arrivals from issue move events, including events recorded before a root was configured. A release " +
			"change or rollback does not change the event order. For definitions that joined in one move, " +
			"approval order breaks ties. Moving within the root does not move a definition ahead of an existing " +
			"one. Earlier approvals retain their place when the setting names the root. A conflicting document's " +
			"findings identify the currently listed definition. If the defining document leaves the root, the " +
			"next definition governs. The move does not rewrite either document. Approval locks the root's list " +
			"before reading it. A move into a different root takes that root's lock before writing the move " +
			"event. Two approvals under one root therefore run in sequence. The second can return 409 SPEC_FORM " +
			"for defining a term the first approval added. During a rolling deployment with a release that lacks " +
			"the form gate, a move on that release does not take the list lock. Its order relative to a " +
			"concurrent approval can vary. An approval on that release can also introduce a second definition.\n\n" +
			"A definition breaks the form if another document owns the governing definition. Dispatch uses the " +
			"first approved definition in join order that the request does not replace or that the requested " +
			"version still defines. For a named document it checks that document's requested version. The root's " +
			"terms.md comes first in the approved order. If a request drops the governing definition, Dispatch " +
			"compares against the next eligible definition. The root's terms.md cannot add a term that a " +
			"different approved document already defines. If no approved definition governs, the first definition " +
			"in the request governs. A second definition in the same request breaks the form. The finding names " +
			"the term and its defining document. To change the definition, edit its defining document and request " +
			"approval of that document.\n\n" +
			"If a covered text breaks the form, the route writes nothing and returns 409 SPEC_FORM with code, " +
			"error, refusal, next_step, findings and findings_total. Each finding has document, artifact_id, " +
			"version, node, kind, where, rule, detail and excerpt. The error combines refusal and next_step on " +
			"separate lines. The refusal uses the finding's detail for each listed finding. Clients with their " +
			"own next step can show refusal alone. The response holds at most " + strconv.Itoa(specFormFindingsHeld) +
			" findings and findings_total " +
			"counts them all. The error starts with the number of affected texts, then lists the first " +
			strconv.Itoa(specform.ListedFindings()) + " " +
			"findings, one line per finding. It names a dispatch spec-form command that lists at most the first " +
			strconv.Itoa(specFormFindingsHeld) + " findings when more are available. A person's Approve action runs the same form check. Its " +
			"refusal also carries changes_reason for a request for changes. The form gate does not refuse a " +
			"request for changes. When the named document is in scope and the call judges it, spec_form contains " +
			"root, texts, terms and unread. The texts object counts the checked texts by kind. The terms field " +
			"counts terms in the root's list. Each unread entry contains document, artifact_id, issue, version " +
			"and line. A refusal shows the unread lines after its findings.\n\n" +
			"When reopening an issue or repairing withdrawals, Dispatch checks the versions the restored request " +
			"would name. If they break the form, it leaves the request resolved and records the findings as its " +
			"reason. A carried approval checks the carried version and the named versions of the other documents " +
			"in the open request, just as Approve does. If any covered text breaks the form, Dispatch does not " +
			"carry approval or answer the request. The person's own Approve returns the refusal. The " +
			"backfill-block-ids and backfill-anchor-blocks commands use the same form gate as the server for " +
			"carried approvals. They read DISPATCH_SPEC_ROOTS and the server origins from DISPATCH_SERVER_URL, " +
			"DISPATCH_SERVED_ORIGINS and DISPATCH_FORMER_ORIGINS. The form gate does not judge an approval " +
			"outside a root. Moving the issue under a root does not revoke an existing approval. Use GET " +
			"/api/v2/artifacts/{id}/spec-form to read the findings and the root's list of terms without changing " +
			"the document." +
			" The v2 answer has artifact_id, version, approval, coverage, coverage_unread and ask. It answers 200 " +
			"with ask null when all named documents already stand approved at their current versions. Otherwise ask has the v2 ask-write " +
			"shape. spec_form is present only when the named document is in scope and this call judges it. " +
			"400 NOT_DOCUMENT for a file or image, 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.requestArtifactApprovalV2,
		Resource: "approval-requests", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: approvalRequestInput{}, Optional: true},
		Shape: routeShape{
			Status: http.StatusCreated, Response: approvalRequestV2{},
			Also:     []routeAnswer{{Status: http.StatusOK, Body: approvalRequestV2{}}},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: specFormError{}}},
		},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal, artifactNotDocumentRefusal,
			valuePastBoundRefusal, noSettledVersionRefusal,
			{Condition: apicode.ApprovalWaitsOnPerson, Code: apicode.ApprovalWaitsOnHuman},
			{Condition: apicode.NotTheSpec, Code: apicode.NotSpecDocument},
			{Condition: apicode.VerificationDocumentMissing, Code: apicode.NoVerificationDocument},
			{Condition: apicode.ApprovalOfPlan, Code: apicode.PlanApprovedByReview},
			{Condition: apicode.SummaryBlank, Code: apicode.SummaryInput},
			specFormBrokenRefusal,
		},
	}
})
