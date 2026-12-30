// -*- mode: Bluespec; -*-
/// The instances of notice_delivery that the checks run. The ci depth keeps each planted fault's
/// counterexample in reach: two changes of the role's holder, no change of the controller, one
/// loss, and the stream clock one unit ahead of the listener's. The deep depth adds churn, a
/// controller that comes and goes, a project pause, a second loss, and a stream clock level with
/// the listener's.
module notice_delivery_ci {
  import notice_delivery(BUDGET = { churn: 2, ctrl: 0, losses: 1 }, SKEWS = Set(1)) as M from "./notice_delivery"
  action init = M::init
  action step = M::step
  val reachesSomeone = M::reachesSomeone
  val exactlyOnePair = M::exactlyOnePair
  val exactlyOnePairByTlc = M::exactlyOnePair
  val reachedMeansTaken = M::reachedMeansTaken
  observation keptCopyTaken = M::keptCopyTaken
  observation receiptEndedIt = M::receiptEndedIt
  observation storedFrameTakenOver = M::storedFrameTakenOver
  observation shortKeepTaken = M::shortKeepTaken
  observation keptCopyAfterAtOnceMove = M::keptCopyAfterAtOnceMove
  observation outageOnControllerLetter = M::outageOnControllerLetter
  observation fellBackWithoutLetter = M::fellBackWithoutLetter
  observation lateLetterIgnored = M::lateLetterIgnored
  observation deliveredOnRepublish = M::deliveredOnRepublish
}

module notice_delivery_deep {
  import notice_delivery(BUDGET = { churn: 3, ctrl: 2, losses: 2 }, SKEWS = Set(0, 1)) as M from "./notice_delivery"
  action init = M::init
  action step = M::step
  val reachesSomeone = M::reachesSomeone
  val exactlyOnePair = M::exactlyOnePair
  val reachedMeansTaken = M::reachedMeansTaken
  observation keptCopyTaken = M::keptCopyTaken
  observation receiptEndedIt = M::receiptEndedIt
  observation storedFrameTakenOver = M::storedFrameTakenOver
  observation shortKeepTaken = M::shortKeepTaken
  observation keptCopyAfterAtOnceMove = M::keptCopyAfterAtOnceMove
  observation outageOnControllerLetter = M::outageOnControllerLetter
  observation fellBackWithoutLetter = M::fellBackWithoutLetter
  observation lateLetterIgnored = M::lateLetterIgnored
  observation deliveredOnRepublish = M::deliveredOnRepublish
}
