package binancecopy

import (
	"context"
	"errors"
)

// HistorySince requires a row older than the confirmed zero-position boundary.
// A short/empty page alone is not evidence of complete history.
func (c *Client) HistorySince(ctx context.Context, since int64) (Snapshot, error) {
	if since <= 0 {
		return Snapshot{}, errors.New("confirmed source baseline required")
	}
	return c.readHistory(ctx, "", since, 24)
}
