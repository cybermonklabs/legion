import re
exec(open('report.py').read().split("print(len(tests)")[0])
fn=lambda n: prod[n]['kind']=='func'
info={}
for d in tests:
    seen,direct=closure(d['name'])
    by=collections.defaultdict(set)
    for u in direct:
        if fn(u): by[dest[u].rstrip('?')].add(u)
    info[d['name']]=(d,by,seen,direct)
cls={}
for l in open('tests.tsv'):
    f,n,c,*_=l.rstrip('\n').split('\t'); cls[n]=(f,c)
KEEP_EXTRA='''TestTwentyThousandShrunkCappedUploadsAgreeWithTheReadingOracle TestEachUploadOfACorpusAlignsWithinTheBudget
TestEachCostShapeAlignsWithinTheBoundAndKeepsTheIDsOfItsUniqueBlocks TestTheUploadAlignmentHoldsItsInvariantsOnFortyBlockCappedDraws
TestFallbackOracleOriginalContextFixtures TestPhaseIDOracleRetainsOriginalDrawnFallbackTrees TestTheStandInOracleRequiresDroppedValueAndForcedPlaces
TestEveryStandInIsWhereEveryBestReadingKeepsItsBlock TestTheIndependentReadingsHoldTheTailOfAMoveAcrossRules TestTheNetsFailAPartReportedDegradedWithinItsShare
TestTheReadingOracleRefusesEveryKnownBreakAndKeepsEachDecidedStandIn TestAMoveAcrossRulesKeepsTheIDsAndStandInsOfTheUnchangedTail
TestAnUploadKeepsTheIDsEachAlignmentRowNames TestTheStandInsOfEachRowAtBudgetZeroAreAmongTheRowsOwn TestEveryAttributeEncodingIsTheBases
TestTheSearchsPoolsAndBoundsKeepTheAnswerOfEachStandInRow TestABlockOfAWholeContentUniqueInBothTextsKeepsItsIDAtEveryBudget TestAnUploadGivesAChangedLeafAFreshID
TestAnUploadKeepsAnUntypedContainersIDWhenItsContentsChange TestAnUploadKeepsBothIDsOfAHeading TestAnUploadKeepsTheIDsOfTheBlocksItLeavesUnchanged
TestAnUploadSupplyingAnAnchorSpanKeepsTheOriginalParagraphsIDAndStandIn TestAnUploadedBlockStandsForALiveBlockOnlyWhereNoOtherCould
TestThePairingOfAnUploadGrowsWithTheDocumentNotItsSquare TestTheParseAnswersTheStandInsOfItsOwnAlignment TestTheParsesStandInsRefuseATreeWhoseBlocksStandElsewhere
TestAFallenBackPartCarriesIDsAsTheUpdatePairsItsChildren TestCommentTrialWrites TestAnEditFinderAnswersAsASearchOfTheWholeText
TestTheReadAfterAWriteMakesOnlyTheNodesOnItsPath TestFindMarkReadsEachOfTwoMarksOfOneTypeOnOneRun TestAnEverydayEditOfTwoHundredCopiesLeavesEachUnchangedCopyStandingInOnlyAtItsOwnPlace
TestOnlyTheRequirementNodesAWriteAddsAreResolved TestTaskBoxQuotesAgree TestUncoveredBlocksIsWhatOfARemovalTheGuardDoesNotCover
TestAWriteAnswersNoTreeThatHoldsBlocksReadUnderOtherRules TestAnEditOfOneBlockListsNothingInTheOthers TestAnEditOfOneCellListsTheOtherRowsAndNotTheirCells
TestAWriteIntoAnInexactDocumentStoresTheSameUpdate TestAWriteSkipsWhatTheEditLeftAlone TestAWriteThatSkipsUnchangedBlocksStoresTheSameUpdate
TestOnlyADocumentReadFromItsElementsSaysWhichNodesAreInexact TestAWriteThatSkipsUnchangedRowsStoresTheSameUpdate TestAWordTypedAtAnEdgeStandsOutsideTheNewText
TestUpdateWritesEachRunWithItsMarks TestNullAttributesSurviveABrowserEdit TestUpdateAppliesMarksToInsertedTextAtRunBoundary TestUpdatePreservesMarksAcrossAstralEdit
TestUpdateRewritesEmojiThatShareHalfOfAPair TestUpdateIsLinearInTheBlockCount TestUnescapeTablePipesLeavesTheTreeGoldmarksTransformerDoes
TestFindQuoteHeadingMarkerToleratesInlineMarkdownAndWhitespace TestFindQuoteMatchesHeadingWrittenWithATXMarker TestTableRowsColumnIsTheIndexDeleteTableColumnTakes
TestMinutesAttributeReadsStoredCountsAndKeepsThoseAWriteLeavesUnchanged TestBlockIndexesAnswerTwoBlockIndexLookups TestCountTasks TestCountTasksMarkdownAgreesWithCountTasks
TestCountTasksSkipsAnEmptiedTaskHoldingBlocks TestPlanTaskSizeIsWholeMinutes TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt
TestTheZeroValidDocumentWantsADocument TestAZeroValidDocumentRefusesAsItsExportedCounterpartsRefuseANilTree TestWithoutImageLinksTakesTheLinksOffImagesAlone
TestRepeatedBlockIDJudgesOnlyWhatTheWriteAdds TestWithBlockIDsGivesTheIDsOfEnsureBlockIDsAndSharesTheRest TestABlocksTextIsNotCopiedForEachPieceOfIt
TestAnIssueAttributeNamesExactlyOneIssue TestDocumentSinceIsTheHighestSinceTheDocumentHolds TestABlocksAttributesAreWalkedInOneOrder
TestAnEnumDefaultANewerStoreMovedInstallsAsThisBuildsOwn TestCountAndOrderRulesAreNotJudged TestTheBoundaryRowsOfTheSpec
TestTokenJSONIsWhatEncodingJSONMakesOfTheRepresentation TestTokenJSONTracksMarksButNotIdentityOrServerState TestEncodeTokenJSONIsWhatEncodingJSONMakesOfEveryDocument
TestEncodeTokenJSONLeavesOutServerOwnedAttributes TestComparingTwoTokensReadsEachBlockOnce TestAskContentErrorNamesTheAskByItsQuestion
TestEveryTypedBlockIsValidInEachStateOfItsAttributes TestTypedBlockNamesItsUndeclaredAttributesSorted TestWaitingOpenersFindTheBlockAsItsMarkdownIsWrittenAndRendered
TestTheDisplayEncodingLeavesOutOnlyWhatTheSchemaFillsBack TestTheDisplayEncodingWritesATypedBlockWhole TestTheDisplayEncodingWritesNoDefaultAttribute
TestTheDisplayWireOfAnImage TestNodeDisplayJSONBoundedCountsEscapedStyledLinkExactly TestNodeDisplayJSONBoundedRefusesBeforeExpandedConversion
TestDisplayJSONBoundedEmptyAndNegativeLimits TestADisplayTreeDecodesToTheTreeItWasEncodedFrom TestAVersionsBlocksTakeIDsDerivedFromTheArtifactAndTheirContent
TestAnUploadLeavesTypedTextUnchanged TestAnUploadThatChangesTypedTextGivesItsBlockAnotherID TestStripAnchorMarksSharesNothingWithItsDocument
TestTwoTreesRenderAsOneWhereOnlyAnchorMarksTellThemApart TestATableCellsColspanHasOneTypeInEveryTree'''.split()
KEEP_EXTRA+=[n for n in info if n.startswith('TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOn')]
keep=set()
for n,(f,c) in cls.items():
    if c in('tool-only','unaffected') or n in KEEP_EXTRA: keep.add(n)
for n in KEEP_EXTRA: assert n in cls,n
calls={n:[u for u in (d['uses'] or []) if u in prod and prod[u]['kind']=='func'] for n,d in prod.items()}
def reach(ns):
    s=set(); st=list(ns)
    while st:
        n=st.pop()
        if n in s or dest[n].startswith('goes'): continue
        s.add(n); st+=calls.get(n,[])
    return s
cov=reach([u for n in keep for by in [info[n][1]] for k in by if k!='goes' for u in by[k]])
if __name__=='__main__':
    allr=reach([u for n in info for by in [info[n][1]] for k in by if k!='goes' for u in by[k]])
    lost=sorted(allr-cov, key=lambda n:(dest[n],prod[n]['file']))
    print(len(keep),len(allr),'lost direct coverage',len(lost))
    for n in lost:
        who=[t for t in info if t not in keep and n in info[t][1].get(dest[n].rstrip('?'),())]
        if who: print(dest[n],prod[n]['file'],n,'<-',' '.join(who[:5]),len(who))
