#include "textflag.h"

TEXT ·drainHandlerPC(SB),NOSPLIT,$0-8
	MOVD $drainHandler<>(SB), R0
	MOVD R0, ret+0(FP)
	RET

TEXT ·drainRestorerPC(SB),NOSPLIT,$0-8
	MOVD $drainRestorer<>(SB), R0
	MOVD R0, ret+0(FP)
	RET

TEXT drainHandler<>(SB),NOSPLIT|NOFRAME,$0
	MOVWU 16(R1), R3               // si_pid
	CBNZW R3, done
	MOVWU 8(R1), R3                // si_code
	CBZW R3, notify                // SI_USER
	CMPW $-6, R3                   // SI_TKILL
	BEQ notify
	CMPW $0x80, R3                 // SI_KERNEL
	BNE done
notify:
	MOVWU ·drainEventFD(SB), R0
	MOVD $·drainEventWord(SB), R1
	MOVD $8, R2
	MOVD $64, R8                   // write
	SVC $0
done:
	RET

TEXT drainRestorer<>(SB),NOSPLIT|NOFRAME,$0
	MOVD $139, R8                  // rt_sigreturn
	SVC $0
	UNDEF
