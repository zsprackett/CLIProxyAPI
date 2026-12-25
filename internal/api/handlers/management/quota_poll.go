package management

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// PollCredentialQuota polls one credential's quota upstream at once and
// returns its snapshot. An upstream failure is a 200 whose snapshot carries
// last_poll.error, so the panel keeps the stale windows.
func (h *Handler) PollCredentialQuota(c *gin.Context) {
	if h.authManager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "core auth manager unavailable"})
		return
	}
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	if errBindJSON := c.ShouldBindJSON(&req); errBindJSON != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	authIndex := strings.TrimSpace(req.AuthIndex)
	if authIndex == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "auth_index is required"})
		return
	}
	auth := h.authByIndex(authIndex)
	if auth == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "auth not found"})
		return
	}
	snapshot, errPoll := h.authManager.PollQuotaNow(c.Request.Context(), auth.ID)
	switch {
	case errPoll == nil:
		c.JSON(http.StatusOK, gin.H{"quota_snapshot": snapshot})
	case errors.Is(errPoll, coreauth.ErrQuotaAuthNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "auth not found"})
	case errors.Is(errPoll, coreauth.ErrQuotaNotPollable):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "credential has no quota to poll"})
	case errors.Is(errPoll, coreauth.ErrQuotaPollHomeMode):
		c.JSON(http.StatusConflict, gin.H{"error": "quota polling is disabled in Home mode"})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("failed to poll quota: %v", errPoll)})
	}
}
