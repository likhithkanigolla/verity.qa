package comments

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"verity-qa/internal/auth"
	"verity-qa/internal/web"
)

type NotificationHandler struct {
	repo     Repository
	renderer *web.Renderer
	basePath string
}

type notificationPageData struct {
	Notifications []MentionNotification
	UnreadCount   int
	CSRFToken     string
}

func NewNotificationHandler(repo Repository, renderer *web.Renderer, basePath string) *NotificationHandler {
	return &NotificationHandler{repo: repo, renderer: renderer, basePath: strings.TrimRight(basePath, "/")}
}

func (h *NotificationHandler) List(w http.ResponseWriter, r *http.Request) {
	if h.repo == nil {
		http.Error(w, "Notifications are unavailable.", http.StatusServiceUnavailable)
		return
	}
	actor, _ := auth.UserFromContext(r.Context())
	if actor == nil {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return
	}
	notifications, err := h.repo.ListMentionNotifications(r.Context(), actor.ID)
	if err != nil {
		http.Error(w, "Unable to load notifications.", http.StatusInternalServerError)
		return
	}
	data := notificationPageData{Notifications: notifications, CSRFToken: actor.CSRFToken}
	for _, notification := range notifications {
		if !notification.Read {
			data.UnreadCount++
		}
	}
	h.renderer.RenderBlock(w, http.StatusOK, "projects.html", "mention_notifications", data)
}

func (h *NotificationHandler) Open(w http.ResponseWriter, r *http.Request) {
	if h.repo == nil {
		http.Error(w, "Notifications are unavailable.", http.StatusServiceUnavailable)
		return
	}
	actor, _ := auth.UserFromContext(r.Context())
	if actor == nil {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return
	}
	notificationID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || notificationID <= 0 {
		http.NotFound(w, r)
		return
	}
	target, err := h.repo.ReadMentionNotification(r.Context(), notificationID, actor.ID)
	if errors.Is(err, ErrNotificationNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Unable to open notification.", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, h.basePath+target, http.StatusSeeOther)
}
