/-
What the packages with package-level variables hold once they are initialised, for the packages this
project translates. Each fact is a definition of what has to be shown. Only `internal` has its
initialiser proved (`Proof/CedarInternal.lean`). For the others that is still open, and no theorem may
be read as if it were done.
-/

module

public import CipherProof.Proof.CedarInternal
public import Perennial.Proof.time.Base
public import Perennial.Proof.slices.Base
public import Perennial.Proof.«internal».stringslite.Base
public import Perennial.Code.regexp
public import Perennial.GeneratedProof.regexp
public import Perennial.Code.github_com.cedar_policy.cedar_go.types
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.types
public import Perennial.Code.github_com.cedar_policy.cedar_go.x.exp.ast
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.x.exp.ast
public import Perennial.Code.github_com.cedar_policy.cedar_go.x.exp.schema.validate
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.x.exp.schema.validate
public import Perennial.Code.github_com.cedar_policy.cedar_go.«internal».eval
public import Perennial.Code.github_com.sjawhar.envoy.«internal».cipher.policyrev

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section state
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]

/-- The global `X` holds one value for good. -/
abbrev holds (V : Type) [ZeroVal V] [TypedPointsto (GF := GF) V] (X : GoString) : IProp GF :=
  iprop(∃ v : V, typedPointsto (globalAddr X) v DFrac.discard)

section types
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]

/-- cedar-go's `types` has 23 variables. Eighteen are errors with a fixed text; four of those are the
errors of `internal` under another name. The others are two dates, two tables of units and the list of
reserved keys. -/
abbrev cedarGoTypesState : IProp GF :=
  iprop(errors.newVar github_com.cedar_policy.cedar_go.types.errInvalidAnnotationKey go!"invalid annotation key" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errDatetime go!"error parsing datetime value" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errDecimal go!"error parsing decimal value" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errDuration go!"error parsing duration value" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errIP go!"error parsing ip value" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONInvalidEntity go!"invalid entity" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errInvalidPath go!"invalid path" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errInvalidEntityType go!"invalid entity type" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errInvalidUID go!"invalid EntityUID" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONInvalidExtn go!"invalid extension" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONDecode go!"error decoding json" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONLongOutOfRange go!"long out of range" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONUnsupportedType go!"unsupported type" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONExtFnMatch go!"json extn mismatch" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONExtNotFound go!"json extn not found" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONEntityNotFound go!"json entity not found" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONReservedKey go!"record uses reserved key" ∗
    errors.newVar github_com.cedar_policy.cedar_go.types.errJSONInvalidPatternComponent
      go!"invalid pattern component" ∗
    holds time.Time github_com.cedar_policy.cedar_go.types.maxDatetime ∗
    holds time.Time github_com.cedar_policy.cedar_go.types.minDatetime ∗
    holds Loc github_com.cedar_policy.cedar_go.types.unitToMillis ∗
    holds GoSlice github_com.cedar_policy.cedar_go.types.unitOrder ∗
    holds (GoArray github_com.cedar_policy.cedar_go.types.String 2)
      github_com.cedar_policy.cedar_go.types.reservedKeys)
end types

/-- `validate` has one variable, the table of the extension functions' types. -/
abbrev cedarGoValidateState : IProp GF :=
  iprop(holds Loc github_com.cedar_policy.cedar_go.x.exp.schema.validate.extFuncTypes)

/-- The variables of `regexp` that nothing writes after its initialisation. It also has three pools and
one array of them, which its functions do write. They are not described here, and a proof about a
match will need them. -/
abbrev regexpState : IProp GF :=
  iprop(holds GoSlice regexp.noRune ∗ holds GoSlice regexp.noNext ∗
    holds GoSlice regexp.anyRuneNotNL ∗ holds GoSlice regexp.anyRune)

/-- `internal/eval` has ten error values. -/
abbrev cedarGoEvalState : IProp GF :=
  iprop(holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errOverflow ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errUnknownExtensionFunction ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errArity ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errAttributeAccess ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errTagAccess ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errEntityNotExist ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errUnspecifiedEntity ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errVariable ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.errIgnore ∗
    holds GoInterface github_com.cedar_policy.cedar_go.«internal».eval.ErrType)

/-- `policyrev` has seven error values. -/
abbrev policyrevState : IProp GF :=
  iprop(holds GoInterface github_com.sjawhar.envoy.«internal».cipher.policyrev.ErrKindMissing ∗
    holds GoInterface github_com.sjawhar.envoy.«internal».cipher.policyrev.ErrKindAmbiguous ∗
    holds GoInterface github_com.sjawhar.envoy.«internal».cipher.policyrev.ErrKindInvalid ∗
    holds GoInterface github_com.sjawhar.envoy.«internal».cipher.policyrev.ErrHeadMoved ∗
    holds GoInterface github_com.sjawhar.envoy.«internal».cipher.policyrev.ErrConfiguration ∗
    holds GoInterface github_com.sjawhar.envoy.«internal».cipher.policyrev.ErrIncomplete ∗
    holds GoInterface github_com.sjawhar.envoy.«internal».cipher.policyrev.ErrActivationWaiting)

end state

end Perennial.CipherBridge
