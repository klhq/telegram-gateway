package main

import (
	"context"
	"errors"
	"math"
	"time"
)

// sendDeadline bounds each /send request. It stays below the server's
// 10 second WriteTimeout so the handler always answers before the cut.
var sendDeadline = 9 * time.Second

var errRateLimited = errors.New("rate limit exceeded")

// acquireSendSlot takes one global and one per-chat rate-limit token. If
// either is not free within the configured max wait, it takes nothing and
// returns errRateLimited with the wait the caller would need. If ctx ends
// while waiting, it gives the tokens back and returns ctx's error.
func (gw *Gateway) acquireSendSlot(ctx context.Context, chatID int64) (time.Duration, error) {
	gw.initRateLimiters()
	chatLimiter := gw.getChatLimiter(chatID)

	now := time.Now()
	global := gw.globalLimiter.ReserveN(now, 1)
	chat := chatLimiter.ReserveN(now, 1)
	release := func() {
		global.CancelAt(now)
		chat.CancelAt(now)
	}
	if !global.OK() || !chat.OK() {
		release()
		return time.Second, errRateLimited
	}

	wait := max(global.DelayFrom(now), chat.DelayFrom(now))
	if wait > gw.Config.RateLimits.maxWait() {
		release()
		return wait, errRateLimited
	}
	if wait == 0 {
		return 0, nil
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return 0, nil
	case <-ctx.Done():
		release()
		return 0, ctx.Err()
	}
}

// retryAfterSeconds rounds a wait up to whole seconds, at least 1.
func retryAfterSeconds(wait time.Duration) int {
	return max(int(math.Ceil(wait.Seconds())), 1)
}
