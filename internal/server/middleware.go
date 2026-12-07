package server

import (
	"errors"
	"net/http"
	"time"

	"github.com/gofiber/fiber/v3"
)

func (s *Server) requestLogger() fiber.Handler {
	return func(c fiber.Ctx) error {
		start := time.Now()
		err := c.Next()
		status := c.Response().StatusCode()

		s.logger.InfoContext(c.Context(), "http request",
			"method", c.Method(),
			"path", c.Path(),
			"status", status,
			"duration", time.Since(start),
			"remote_ip", c.IP(),
		)

		return err
	}
}

func (s *Server) headersMiddleware() fiber.Handler {
	return func(c fiber.Ctx) error {
		for k, v := range s.cfg.Web.HTTPHeaders {
			c.Set(k, v)
		}
		c.Set("gosqlapi-server-version", s.version)

		return c.Next()
	}
}

func (s *Server) corsMiddleware() fiber.Handler {
	return func(c fiber.Ctx) error {
		if s.cfg.Web.CORS {
			c.Set(fiber.HeaderAccessControlAllowOrigin, c.Get(fiber.HeaderOrigin))
			c.Set(fiber.HeaderAccessControlAllowCredentials, "true")
			c.Set(fiber.HeaderAccessControlAllowMethods, c.Get("Access-Control-Request-Method"))
			c.Set(fiber.HeaderAccessControlAllowHeaders, c.Get("Access-Control-Request-Headers"))
		}

		if c.Method() == http.MethodOptions {
			c.Set(fiber.HeaderAllow, "GET,POST,PUT,PATCH,DELETE,OPTIONS")
			return c.SendStatus(http.StatusOK)
		}

		return c.Next()
	}
}

func (s *Server) errorHandler(c fiber.Ctx, err error) error {
	status := http.StatusInternalServerError
	if fiberErr, ok := errors.AsType[*fiber.Error](err); ok {
		status = fiberErr.Code
	}

	return s.writeJSONError(c, status, err.Error())
}
